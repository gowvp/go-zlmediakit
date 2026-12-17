package harness

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// parsedResponse 汇总一次 readHTTPResponse 的全部结果，外加解析完后读取器里剩下的字节，
// 用来验证解析器没有多读、也没有少读。
type parsedResponse struct {
	resp     Response
	untilEOF bool
	err      error
	rest     string
}

// parseResponse 把 raw 当作连接上收到的字节，按请求方法 method 解析一条响应。
func parseResponse(t *testing.T, method, raw string) parsedResponse {
	t.Helper()
	br := bufio.NewReader(strings.NewReader(raw))
	resp, untilEOF, err := readHTTPResponse(br, method)
	rest, readErr := io.ReadAll(br)
	if readErr != nil {
		t.Fatalf("读取解析后剩下的字节: %v", readErr)
	}
	return parsedResponse{resp: resp, untilEOF: untilEOF, err: err, rest: string(rest)}
}

// responseCase 是一条解析成功的用例：输入字节、期望的响应、体是否靠连接关闭收齐、解析后剩余字节。
type responseCase struct {
	name     string
	method   string
	raw      string
	want     Response
	untilEOF bool
	rest     string
}

// okResponseCases 覆盖各种合法响应的解析结果。
var okResponseCases = []responseCase{
	{
		name: "Content-Length 定界且不多读",
		raw:  "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhelloNEXT",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"Content-Length", "5"}}, Body: []byte("hello")},
		rest: "NEXT",
	},
	{
		name: "没有原因短语",
		raw:  "HTTP/1.1 200\r\nContent-Length: 0\r\n\r\n",
		want: Response{Version: "HTTP/1.1", Status: 200, Headers: []Header{{"Content-Length", "0"}}},
	},
	{
		name: "原因短语为空且版本是 1.0",
		raw:  "HTTP/1.0 200 \r\nContent-Length: 0\r\n\r\n",
		want: Response{Version: "HTTP/1.0", Status: 200, Headers: []Header{{"Content-Length", "0"}}},
	},
	{
		name: "重复头不合并且保留名字大小写",
		raw:  "HTTP/1.1 200 OK\r\nX-Foo: a\r\nx-foo: b\r\nContent-Length: 0\r\n\r\n",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"X-Foo", "a"}, {"x-foo", "b"}, {"Content-Length", "0"}}},
	},
	{
		name: "头值两端空白去掉且折行并入上一个头",
		raw:  "HTTP/1.1 200 OK\r\nX: \t v \t\r\nX-Long: a\r\n  b\r\n\tc\r\nContent-Length: 0\r\n\r\n",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"X", "v"}, {"X-Long", "a b c"}, {"Content-Length", "0"}}},
	},
	{
		name: "头值里可以有冒号",
		raw:  "HTTP/1.1 302 Found\r\nLocation: http://h:80/x\r\nContent-Length: 0\r\n\r\n",
		want: Response{Version: "HTTP/1.1", Status: 302, Reason: "Found", Headers: []Header{{"Location", "http://h:80/x"}, {"Content-Length", "0"}}},
	},
	{
		name: "状态行之前允许有空行",
		raw:  "\r\n\r\nHTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"Content-Length", "0"}}},
	},
	{
		name: "204 不读体",
		raw:  "HTTP/1.1 204 No Content\r\nContent-Length: 5\r\n\r\nhello",
		want: Response{Version: "HTTP/1.1", Status: 204, Reason: "No Content", Headers: []Header{{"Content-Length", "5"}}},
		rest: "hello",
	},
	{
		name: "304 不读体",
		raw:  "HTTP/1.1 304 Not Modified\r\n\r\nBODY",
		want: Response{Version: "HTTP/1.1", Status: 304, Reason: "Not Modified"},
		rest: "BODY",
	},
	{
		name:   "HEAD 的响应不读体",
		method: "HEAD",
		raw:    "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello",
		want:   Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"Content-Length", "5"}}},
		rest:   "hello",
	},
	{
		name: "100 带头后接最终响应",
		raw:  "HTTP/1.1 100 Continue\r\nX-Interim: 1\r\n\r\nHTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"Content-Length", "2"}}, Body: []byte("ok")},
	},
	{
		name: "100 不带头后接最终响应",
		raw:  "HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"Content-Length", "0"}}},
	},
	{
		name: "103 之后接最终响应",
		raw:  "HTTP/1.1 103 Early Hints\r\nLink: </a.css>\r\n\r\nHTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"Content-Length", "0"}}},
	},
	{
		name: "101 带头是最终响应且后面的字节不动",
		raw:  "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n\x81\x00",
		want: Response{Version: "HTTP/1.1", Status: 101, Reason: "Switching Protocols", Headers: []Header{{"Upgrade", "websocket"}, {"Connection", "Upgrade"}}},
		rest: "\x81\x00",
	},
	{
		name: "101 不带头也不会去读下一段头",
		raw:  "HTTP/1.1 101 Switching Protocols\r\n\r\nFRAME",
		want: Response{Version: "HTTP/1.1", Status: 101, Reason: "Switching Protocols"},
		rest: "FRAME",
	},
	{
		name: "无长度无 chunked 读到连接关闭",
		raw:  "HTTP/1.1 200 OK\r\n\r\npartial",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Body: []byte("partial")},

		untilEOF: true,
	},
	{
		name: "Content-Length 重复且一致",
		raw:  "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nContent-Length: 2\r\n\r\nhi",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"Content-Length", "2"}, {"Content-Length", "2"}}, Body: []byte("hi")},
	},
}

// chunkedResponseCases 覆盖 chunked 编码的合法写法。
var chunkedResponseCases = []responseCase{
	{
		name: "两块拼接",
		raw:  "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n2\r\nde\r\n0\r\n\r\n",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"Transfer-Encoding", "chunked"}}, Body: []byte("abcde"), Chunked: true},
	},
	{
		name: "块扩展被忽略",
		raw:  "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5;ext=1\r\nhello\r\n0\r\n\r\n",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"Transfer-Encoding", "chunked"}}, Body: []byte("hello"), Chunked: true},
	},
	{
		name: "十六进制大写",
		raw:  "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nA\r\n0123456789\r\n0\r\n\r\n",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"Transfer-Encoding", "chunked"}}, Body: []byte("0123456789"), Chunked: true},
	},
	{
		name: "尾部头读完丢弃且不多读",
		raw:  "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nok\r\n0\r\nX-Trailer: 1\r\n\r\nNEXT",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"Transfer-Encoding", "chunked"}}, Body: []byte("ok"), Chunked: true},
		rest: "NEXT",
	},
	{
		name: "chunked 优先于 Content-Length",
		raw:  "HTTP/1.1 200 OK\r\nContent-Length: 99\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nok\r\n0\r\n\r\n",
		want: Response{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"Content-Length", "99"}, {"Transfer-Encoding", "chunked"}}, Body: []byte("ok"), Chunked: true},
	},
}

// diffResponse 比较两条响应，一致返回空串，否则指出第一处不同。
func diffResponse(got, want Response) string {
	switch {
	case got.Version != want.Version:
		return fmt.Sprintf("版本 %q != %q", got.Version, want.Version)
	case got.Status != want.Status:
		return fmt.Sprintf("状态码 %d != %d", got.Status, want.Status)
	case got.Reason != want.Reason:
		return fmt.Sprintf("原因短语 %q != %q", got.Reason, want.Reason)
	case !slices.Equal(got.Headers, want.Headers):
		return fmt.Sprintf("头 %v != %v", got.Headers, want.Headers)
	case string(got.Body) != string(want.Body):
		return fmt.Sprintf("体 %q != %q", got.Body, want.Body)
	case got.Chunked != want.Chunked:
		return fmt.Sprintf("Chunked %t != %t", got.Chunked, want.Chunked)
	}
	return ""
}

// runResponseCases 逐条解析并断言响应、untilEOF 标志和剩余字节。
func runResponseCases(t *testing.T, cases []responseCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			method := c.method
			if method == "" {
				method = "GET"
			}
			got := parseResponse(t, method, c.raw)
			if got.err != nil {
				t.Fatalf("解析失败: %v", got.err)
			}
			if d := diffResponse(got.resp, c.want); d != "" {
				t.Errorf("响应不符: %s", d)
			}
			if got.untilEOF != c.untilEOF {
				t.Errorf("untilEOF = %t, 期望 %t", got.untilEOF, c.untilEOF)
			}
			if got.rest != c.rest {
				t.Errorf("解析后剩余 %q, 期望 %q", got.rest, c.rest)
			}
		})
	}
}

// TestReadHTTPResponse_wellFormed 合法响应的解析结果、剩余字节和 untilEOF 标志。
func TestReadHTTPResponse_wellFormed(t *testing.T) {
	runResponseCases(t, okResponseCases)
}

// TestReadHTTPResponse_chunked chunked 响应的各种合法写法。
func TestReadHTTPResponse_chunked(t *testing.T) {
	runResponseCases(t, chunkedResponseCases)
}

// errResponseCase 是一条应当解析失败的用例，wantErr 是完整的错误文案。
type errResponseCase struct {
	name    string
	method  string
	raw     string
	wantErr string
}

// head200 是用来拼错误用例的公共响应头前缀。
const head200 = "HTTP/1.1 200 OK\r\n"

// errResponseCases 覆盖各种畸形响应，错误文案里的“已读字节数”必须是真实消费的字节数。
var errResponseCases = []errResponseCase{
	{name: "空流", raw: "", wantErr: "读状态行: EOF（已读 0 字节）"},
	{name: "状态行没有换行就结束", raw: "HTTP/1.1 200", wantErr: "读状态行: EOF（已读 12 字节）"},
	{name: "状态行只有版本", raw: "HTTP/1.1\r\n\r\n", wantErr: `状态行畸形: "HTTP/1.1"（已读 10 字节）`},
	{name: "版本不是 HTTP/", raw: "FOO 200 OK\r\n\r\n", wantErr: `状态行畸形: "FOO 200 OK"（已读 12 字节）`},
	{name: "状态码两位", raw: "HTTP/1.1 20 OK\r\n\r\n", wantErr: `状态行畸形: "HTTP/1.1 20 OK": 状态码不是三位数字: "20"（已读 16 字节）`},
	{name: "状态码含字母", raw: "HTTP/1.1 2x0 OK\r\n\r\n", wantErr: `状态行畸形: "HTTP/1.1 2x0 OK": 状态码不是三位数字: "2x0"（已读 17 字节）`},
	{name: "状态码小于 100", raw: "HTTP/1.1 099 Low\r\n\r\n", wantErr: `状态行畸形: "HTTP/1.1 099 Low": 状态码小于 100: "099"（已读 18 字节）`},
	{name: "状态行前空行过多", raw: strings.Repeat("\r\n", 9) + head200, wantErr: "状态行之前的空行超过 8 个（已读 18 字节）"},
	{name: "头名含空格", raw: head200 + "Bad Name: x\r\n\r\n", wantErr: `读响应头: 头名非法: "Bad Name"（已读 ` + strconv.Itoa(len(head200+"Bad Name: x\r\n")) + " 字节）"},
	{name: "头行没有冒号", raw: head200 + "NoColon\r\n\r\n", wantErr: `读响应头: 头行缺少冒号: "NoColon"（已读 ` + strconv.Itoa(len(head200+"NoColon\r\n")) + " 字节）"},
	{name: "头续行前面没有头", raw: head200 + " folded\r\n\r\n", wantErr: `读响应头: 头续行前面没有头: " folded"（已读 ` + strconv.Itoa(len(head200+" folded\r\n")) + " 字节）"},
	{name: "头域没有结束就断开", raw: head200 + "X: 1\r\n", wantErr: "读响应头: EOF（已读 " + strconv.Itoa(len(head200+"X: 1\r\n")) + " 字节）"},
	{name: "1xx 中间响应过多", raw: strings.Repeat("HTTP/1.1 100 Continue\r\n\r\n", 17), wantErr: "1xx 中间响应超过 16 个（已读 " + strconv.Itoa(17*len("HTTP/1.1 100 Continue\r\n\r\n")) + " 字节）"},
}

// badLengthCases 列出各种非法 Content-Length 取值与对应的错误原因。
var badLengthCases = []struct{ value, reason string }{
	{"abc", "含非数字字符"},
	{"-5", "含非数字字符"},
	{"+5", "含非数字字符"},
	{"5, 5", "含非数字字符"},
	{"", "空值"},
	{"16777217", "超过上限 16777216 字节"},
}

// TestReadHTTPResponse_malformed 畸形响应必须报错，且错误文案完整、已读字节数真实。
func TestReadHTTPResponse_malformed(t *testing.T) {
	for _, c := range errResponseCases {
		t.Run(c.name, func(t *testing.T) {
			method := c.method
			if method == "" {
				method = "GET"
			}
			got := parseResponse(t, method, c.raw)
			if got.err == nil || got.err.Error() != c.wantErr {
				t.Fatalf("错误 = %v\n期望 %s", got.err, c.wantErr)
			}
		})
	}
}

// TestReadHTTPResponse_badContentLength 非数字、负数、带符号、空值、超上限的 Content-Length 都要报错而不是当作没有。
func TestReadHTTPResponse_badContentLength(t *testing.T) {
	for _, c := range badLengthCases {
		head := head200 + "Content-Length: " + c.value + "\r\n\r\n"
		want := fmt.Sprintf("Content-Length 非法: %q（%s）（已读 %d 字节）", c.value, c.reason, len(head))
		got := parseResponse(t, "GET", head+"hello")
		if got.err == nil || got.err.Error() != want {
			t.Errorf("Content-Length=%q: 错误 = %v\n期望 %s", c.value, got.err, want)
		}
	}
}

// TestReadHTTPResponse_conflictingContentLength 两个互相冲突的 Content-Length 要报错。
func TestReadHTTPResponse_conflictingContentLength(t *testing.T) {
	head := head200 + "Content-Length: 5\r\nContent-Length: 6\r\n\r\n"
	got := parseResponse(t, "GET", head+"hello!")
	want := fmt.Sprintf("Content-Length 冲突: 5 与 6（已读 %d 字节）", len(head))
	if got.err == nil || got.err.Error() != want {
		t.Fatalf("错误 = %v\n期望 %s", got.err, want)
	}
}

// TestReadHTTPResponse_shortBody 体比 Content-Length 短就结束要报错，并带上真实已读字节数。
func TestReadHTTPResponse_shortBody(t *testing.T) {
	head := head200 + "Content-Length: 10\r\n\r\n"
	got := parseResponse(t, "GET", head+"abc")
	want := fmt.Sprintf("读体: unexpected EOF（已读 %d 字节）", len(head)+3)
	if got.err == nil || got.err.Error() != want {
		t.Fatalf("错误 = %v\n期望 %s", got.err, want)
	}
	if string(got.resp.Body) != "abc" {
		t.Errorf("已读到的体 = %q, 期望 %q", got.resp.Body, "abc")
	}
}

// TestReadHTTPResponse_headTooLarge 起始行加头域超过 64KB 要报错，已读字节数落在上限附近。
func TestReadHTTPResponse_headTooLarge(t *testing.T) {
	raw := head200 + strings.Repeat("X: "+strings.Repeat("a", 997)+"\r\n", 80) + "\r\n"
	got := parseResponse(t, "GET", raw)
	re := regexp.MustCompile(`^读响应头: 起始行和头域超过 65536 字节（已读 (\d+) 字节）$`)
	m := re.FindStringSubmatch(fmt.Sprint(got.err))
	if m == nil {
		t.Fatalf("错误 = %v", got.err)
	}
	read, atoiErr := strconv.Atoi(m[1])
	if atoiErr != nil {
		t.Fatalf("已读字节数 %q 不是整数: %v", m[1], atoiErr)
	}
	if read < maxHTTPHeadBytes-2000 || read > maxHTTPHeadBytes+5000 {
		t.Errorf("已读 %d 字节，应接近上限 %d", read, maxHTTPHeadBytes)
	}
}

// TestReadHTTPResponse_untilCloseLimit 读到连接关闭的体超过 16MB 要报错，已读字节数是真实读到的量。
func TestReadHTTPResponse_untilCloseLimit(t *testing.T) {
	head := head200 + "\r\n"
	got := parseResponse(t, "GET", head+strings.Repeat("a", maxHTTPBodyBytes+10))
	want := fmt.Sprintf("读体直到连接关闭: 体超过上限 %d 字节（已读 %d 字节）", maxHTTPBodyBytes, len(head)+maxHTTPBodyBytes+1)
	if got.err == nil || got.err.Error() != want {
		t.Fatalf("错误 = %v\n期望 %s", got.err, want)
	}
	if !got.untilEOF {
		t.Error("体靠连接关闭收齐，untilEOF 应为 true")
	}
}

// TestReadHTTPResponse_exactlyMaxBody 恰好 16MB 的 Content-Length 体可以读完。
func TestReadHTTPResponse_exactlyMaxBody(t *testing.T) {
	head := head200 + "Content-Length: " + strconv.Itoa(maxHTTPBodyBytes) + "\r\n\r\n"
	got := parseResponse(t, "GET", head+strings.Repeat("a", maxHTTPBodyBytes))
	if got.err != nil || len(got.resp.Body) != maxHTTPBodyBytes {
		t.Fatalf("体长 %d, 错误 %v", len(got.resp.Body), got.err)
	}
}
