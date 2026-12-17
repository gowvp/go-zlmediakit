package harness

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
)

// chunkedHead 是 chunked 响应的公共头部。
const chunkedHead = "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n"

// chunkErrCases 列出 chunked 的畸形写法：body 是头部之后的字节，wantErr 去掉“已读”后缀的错误文案，
// consumed 是解析器在报错前应当已经读走的 body 字节数。
var chunkErrCases = []struct {
	name     string
	body     string
	wantErr  string
	consumed int
}{
	{"负数块大小", "-5\r\nhello\r\n0\r\n\r\n", `块大小含非十六进制字符: "-5"`, len("-5\r\n")},
	{"带加号块大小", "+5\r\nhello\r\n0\r\n\r\n", `块大小含非十六进制字符: "+5"`, len("+5\r\n")},
	{"块大小行为空", "\r\n", `块大小为空: ""`, len("\r\n")},
	{"块大小只有扩展", ";ext=1\r\nhello\r\n", `块大小为空: ";ext=1"`, len(";ext=1\r\n")},
	{"块大小溢出", "FFFFFFFFFFFFFFFFFFFF\r\n", `块大小超过上限 16777216 字节: "FFFFFFFFFFFFFFFFFFFF"`, len("FFFFFFFFFFFFFFFFFFFF\r\n")},
	{"块大小刚好超过上限", "1000001\r\n", `块大小超过上限 16777216 字节: "1000001"`, len("1000001\r\n")},
	{"块数据后缺少换行", "5\r\nhelloXY\r\n0\r\n\r\n", `块数据后缺少 CRLF，实际是 "XY"`, len("5\r\nhelloXY\r\n")},
	{"块数据不够就断开", "5\r\nhe", "读块数据: unexpected EOF", len("5\r\nhe")},
	{"没有最后一块就断开", "2\r\nok\r\n", "读块大小行: EOF", len("2\r\nok\r\n")},
	{"尾部头畸形", "0\r\nBad Trailer\r\n\r\n", `读尾部头: 头行缺少冒号: "Bad Trailer"`, len("0\r\nBad Trailer\r\n")},
}

// TestReadHTTPResponse_chunkedMalformed chunked 的畸形写法必须报错而不是 panic 或吞掉，文案与已读字节数都要准确。
func TestReadHTTPResponse_chunkedMalformed(t *testing.T) {
	for _, c := range chunkErrCases {
		t.Run(c.name, func(t *testing.T) {
			got := parseResponse(t, "GET", chunkedHead+c.body)
			want := fmt.Sprintf("读体: %s（已读 %d 字节）", c.wantErr, len(chunkedHead)+c.consumed)
			if got.err == nil || got.err.Error() != want {
				t.Fatalf("错误 = %v\n期望 %s", got.err, want)
			}
		})
	}
}

// TestReadChunkedBody_limit 累计超过 limit 要在读第二块数据之前就报错。
func TestReadChunkedBody_limit(t *testing.T) {
	w := &wireReader{br: bufio.NewReader(strings.NewReader("6\r\nabcdef\r\n6\r\nghijkl\r\n0\r\n\r\n"))}
	body, err := readChunkedBody(w, 10)
	if err == nil || err.Error() != "chunked 体超过上限 10 字节" {
		t.Fatalf("错误 = %v", err)
	}
	if string(body) != "abcdef" {
		t.Errorf("已读到的体 = %q, 期望 %q", body, "abcdef")
	}
}

// TestParseChunkSize 块大小行的取值：十六进制、扩展被忽略、空白被容忍、非法写法报错。
func TestParseChunkSize(t *testing.T) {
	ok := map[string]int{
		"0": 0, "5": 5, "9": 9, "a": 10, "A": 10, "f": 15, "F": 15, "19": 25, "99": 153, "ff": 255, "Ff": 255,
		"5;ext=1": 5, "5 ; x=y": 5, "1000000": maxHTTPBodyBytes, "0000000000000000005": 5,
	}
	for in, want := range ok {
		if got, err := parseChunkSize(in); err != nil || got != want {
			t.Errorf("parseChunkSize(%q) = %d, %v; 期望 %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", " ", "-1", "+1", "0x5", "g", "5g", "1_0", "1000001"} {
		if got, err := parseChunkSize(in); err == nil {
			t.Errorf("parseChunkSize(%q) = %d, 期望报错", in, got)
		}
	}
}

// TestIsHexDigit 对 0 到 255 的每个字节核对：只有 0-9、a-f、A-F 是十六进制数字，边界两侧的字符都不是。
func TestIsHexDigit(t *testing.T) {
	const hexDigits = "0123456789abcdefABCDEF"
	for c := range 256 {
		if got, want := isHexDigit(byte(c)), strings.IndexByte(hexDigits, byte(c)) >= 0; got != want {
			t.Errorf("isHexDigit(%q) = %v，期望 %v", byte(c), got, want)
		}
	}
}

// parsedRequest 汇总一次 readHTTPRequest 的结果和剩余字节。
type parsedRequest struct {
	req  Request
	err  error
	rest string
}

// parseRequest 把 raw 当作连接上收到的字节，按体上限 maxBody 解析一条请求。
func parseRequest(t *testing.T, raw string, maxBody int) parsedRequest {
	t.Helper()
	br := bufio.NewReader(strings.NewReader(raw))
	req, err := readHTTPRequest(br, maxBody)
	rest, readErr := io.ReadAll(br)
	if readErr != nil {
		t.Fatalf("读取解析后剩下的字节: %v", readErr)
	}
	return parsedRequest{req: req, err: err, rest: string(rest)}
}

// TestReadHTTPRequest_body 请求体按 Content-Length、chunked 读取，两者都没有就没有体，且不多读。
func TestReadHTTPRequest_body(t *testing.T) {
	cases := []struct{ name, raw, body, rest string }{
		{"Content-Length", "POST /a HTTP/1.1\r\nHost: h\r\nContent-Length: 3\r\n\r\nabcNEXT", "abc", "NEXT"},
		{"chunked 带尾部头", "POST /a HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nab\r\n1;x=1\r\nc\r\n0\r\nX-T: 1\r\n\r\nNEXT", "abc", "NEXT"},
		{"没有长度没有 chunked 就没有体", "GET /a HTTP/1.1\r\nHost: h\r\n\r\nNEXT", "", "NEXT"},
		{"Content-Length 为 0", "POST /a HTTP/1.1\r\nContent-Length: 0\r\n\r\nNEXT", "", "NEXT"},
	}
	for _, c := range cases {
		got := parseRequest(t, c.raw, 1024)
		if got.err != nil || string(got.req.Body) != c.body || got.rest != c.rest {
			t.Errorf("%s: 体 %q 剩余 %q 错误 %v; 期望体 %q 剩余 %q", c.name, got.req.Body, got.rest, got.err, c.body, c.rest)
		}
	}
}

// TestReadHTTPRequest_line 请求行和头被原样解析：方法、目标、版本、头序与大小写。
func TestReadHTTPRequest_line(t *testing.T) {
	got := parseRequest(t, "POST /index/hook/on_x?a=1 HTTP/1.1\r\nhost: h\r\nX-A: 1\r\nx-a: 2\r\nContent-Length: 2\r\n\r\nhi", 1024)
	want := Request{
		Method: "POST", Target: "/index/hook/on_x?a=1", Version: "HTTP/1.1",
		Headers: []Header{{"host", "h"}, {"X-A", "1"}, {"x-a", "2"}, {"Content-Length", "2"}},
		Body:    []byte("hi"),
	}
	if got.err != nil || fmt.Sprintf("%+v", got.req) != fmt.Sprintf("%+v", want) {
		t.Fatalf("请求 = %+v, 错误 %v\n期望 %+v", got.req, got.err, want)
	}
}

// TestReadHTTPRequest_malformed 畸形请求要返回明确的错误。
func TestReadHTTPRequest_malformed(t *testing.T) {
	cases := []struct{ name, raw, wantErr string }{
		{"空行", "\r\n", `请求行畸形: ""`},
		{"缺版本", "GET /\r\n\r\n", `请求行畸形: "GET /"`},
		{"多余的段", "GET / HTTP/1.1 x\r\n\r\n", `请求行畸形: "GET / HTTP/1.1 x"`},
		{"版本不是 HTTP/", "GET / FTP/1.1\r\n\r\n", `请求行畸形: "GET / FTP/1.1"`},
		{"方法为空", " / HTTP/1.1\r\n\r\n", `请求行畸形: " / HTTP/1.1"`},
		{"目标为空", "GET  HTTP/1.1\r\n\r\n", `请求行畸形: "GET  HTTP/1.1"`},
		{"没有请求行就断开", "", "EOF"},
		{"Content-Length 非数字", "POST / HTTP/1.1\r\nContent-Length: x\r\n\r\n", `Content-Length 非法: "x"（含非数字字符）`},
		{"请求体超过上限", "POST / HTTP/1.1\r\nContent-Length: 11\r\n\r\n01234567890", "请求体 11 字节超过上限 10 字节"},
		{"请求体不够就断开", "POST / HTTP/1.1\r\nContent-Length: 5\r\n\r\nab", "unexpected EOF"},
		{"chunked 超过上限", "POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n6\r\nabcdef\r\n6\r\nghijkl\r\n0\r\n\r\n", "chunked 体超过上限 10 字节"},
		{"头名非法", "GET / HTTP/1.1\r\nBad Name: x\r\n\r\n", `读请求头: 头名非法: "Bad Name"`},
		{"请求行过长", "GET /" + strings.Repeat("a", maxHTTPHeadBytes) + " HTTP/1.1\r\n\r\n", "请求行超过 65536 字节"},
	}
	for _, c := range cases {
		got := parseRequest(t, c.raw, 10)
		if got.err == nil || got.err.Error() != c.wantErr {
			t.Errorf("%s: 错误 = %v\n期望 %s", c.name, got.err, c.wantErr)
		}
	}
}

// TestReadHTTPRequest_maxBodyBoundary 请求体恰好等于上限可以读，超过一个字节就报错。
func TestReadHTTPRequest_maxBodyBoundary(t *testing.T) {
	for _, n := range []int{10, 11} {
		raw := "POST / HTTP/1.1\r\nContent-Length: " + strconv.Itoa(n) + "\r\n\r\n" + strings.Repeat("a", n)
		got := parseRequest(t, raw, 10)
		if (n == 10) != (got.err == nil) {
			t.Errorf("体 %d 字节、上限 10: 错误 = %v", n, got.err)
		}
	}
}
