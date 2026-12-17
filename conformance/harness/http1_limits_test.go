package harness

import (
	"bufio"
	"errors"
	"strings"
	"testing"
)

// newWireReader 把 raw 当作连接上收到的字节，包成 wireReader。
func newWireReader(raw string) *wireReader {
	return &wireReader{br: bufio.NewReader(strings.NewReader(raw))}
}

// TestReadLine_limitBoundary 一行（含行尾换行）恰好等于上限时读成功并统计字节数，多一个字节就报过长。
func TestReadLine_limitBoundary(t *testing.T) {
	const limit = 20
	w := newWireReader(strings.Repeat("a", limit-2) + "\r\n")
	line, err := w.readLine(limit)
	if err != nil || line != strings.Repeat("a", limit-2) || w.n != limit {
		t.Fatalf("恰好上限: 行 %q 已读 %d 字节 错误 %v", line, w.n, err)
	}
	w = newWireReader(strings.Repeat("a", limit-1) + "\r\n")
	if _, err := w.readLine(limit); !errors.Is(err, errLineTooLong) {
		t.Fatalf("多一个字节应报过长，实际 %v", err)
	}
}

// TestReadToEOF_limitBoundary 靠连接关闭定界的体恰好等于上限时读成功，多一个字节报超限并只返回上限以内的部分。
func TestReadToEOF_limitBoundary(t *testing.T) {
	const limit = 10
	body, err := newWireReader(strings.Repeat("b", limit)).readToEOF(limit)
	if err != nil || len(body) != limit {
		t.Fatalf("恰好上限: 体长 %d 错误 %v", len(body), err)
	}
	body, err = newWireReader(strings.Repeat("b", limit+1)).readToEOF(limit)
	if err == nil || err.Error() != "体超过上限 10 字节" || len(body) != limit {
		t.Fatalf("多一个字节: 体长 %d 错误 %v", len(body), err)
	}
}

// TestReadChunkedBody_limitBoundary chunked 体累计恰好等于上限时读成功，多一个字节报超限。
func TestReadChunkedBody_limitBoundary(t *testing.T) {
	const limit = 10
	body, err := readChunkedBody(newWireReader("5\r\nhello\r\n5\r\nworld\r\n0\r\n\r\n"), limit)
	if err != nil || string(body) != "helloworld" {
		t.Fatalf("恰好上限: 体 %q 错误 %v", body, err)
	}
	_, err = readChunkedBody(newWireReader("6\r\nhello!\r\n5\r\nworld\r\n0\r\n\r\n"), limit)
	if err == nil || err.Error() != "chunked 体超过上限 10 字节" {
		t.Fatalf("多一个字节: 错误 %v", err)
	}
}

// responseWithHeadBudgetLeft 构造一条只有一个头的响应：起始行和这个头用掉预算之后，
// 头预算恰好剩 left 个字节留给结束头域的空行。
func responseWithHeadBudgetLeft(left int) string {
	const status = "HTTP/1.1 200 OK"
	headerLine := maxHTTPHeadBytes - len(status) - left
	filler := headerLine - len("X: ") - len("\r\n")
	return status + "\r\nX: " + strings.Repeat("a", filler) + "\r\n\r\n"
}

// TestReadHeaderBlock_budgetBoundary 头预算刚好够放结束的空行时解析成功，少一个字节就报头域超限。
func TestReadHeaderBlock_budgetBoundary(t *testing.T) {
	ok := parseResponse(t, "GET", responseWithHeadBudgetLeft(minBlankLineBytes))
	if ok.err != nil || len(ok.resp.Headers) != 1 || ok.resp.Headers[0].Name != "X" {
		t.Fatalf("预算刚好够: 头 %+v 错误 %v", ok.resp.Headers, ok.err)
	}
	bad := parseResponse(t, "GET", responseWithHeadBudgetLeft(minBlankLineBytes-1))
	if bad.err == nil || !strings.Contains(bad.err.Error(), "起始行和头域超过 65536 字节") {
		t.Fatalf("预算少一个字节应报超限，实际 %v", bad.err)
	}
}

// chunkedEncodingCases 是 hasChunkedEncoding 的判定用例：只有 Transfer-Encoding 头里声明 chunked 才算。
var chunkedEncodingCases = []struct {
	name    string
	headers []Header
	want    bool
}{
	{name: "Transfer-Encoding 是 chunked", headers: []Header{{"Transfer-Encoding", "chunked"}}, want: true},
	{name: "头名与值大小写不敏感", headers: []Header{{"transfer-encoding", "Chunked"}}, want: true},
	{name: "多个编码里带 chunked", headers: []Header{{"Transfer-Encoding", "gzip, chunked"}}, want: true},
	{name: "Transfer-Encoding 是 identity", headers: []Header{{"Transfer-Encoding", "identity"}}, want: false},
	{name: "别的头的值里有 chunked", headers: []Header{{"X-Mode", "chunked"}}, want: false},
	{name: "没有头", headers: nil, want: false},
}

// TestHasChunkedEncoding 只有 Transfer-Encoding 头的值里含 chunked 才判为 chunked。
func TestHasChunkedEncoding(t *testing.T) {
	for _, tc := range chunkedEncodingCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasChunkedEncoding(tc.headers); got != tc.want {
				t.Fatalf("hasChunkedEncoding(%+v) = %v，期望 %v", tc.headers, got, tc.want)
			}
		})
	}
}

// TestValidHTTPHeaderName 头名必须是 RFC 7230 的 token：字母数字的两端、特殊符号表的首尾都合法，
// 紧挨着这些区间的字符、空白、冒号、控制字符和非 ASCII 都不合法。
func TestValidHTTPHeaderName(t *testing.T) {
	valid := []string{"0", "9", "a", "z", "A", "Z", "!", "~", "X-Y_z.1", "Content-Length", "a`b"}
	for _, name := range valid {
		if !validHTTPHeaderName(name) {
			t.Errorf("%q 应当合法", name)
		}
	}
	invalid := []string{"", " ", "a b", "a:b", "é", "/", ":", "@", "[", "{", "(", "a\x7f", "\x00", "a\tb"}
	for _, name := range invalid {
		if validHTTPHeaderName(name) {
			t.Errorf("%q 应当不合法", name)
		}
	}
}
