package harness

import (
	"bytes"
	"slices"
	"testing"
)

// TestWriteHTTPRequest_exactBytes 请求按字节原样写出：缺省方法和版本、头序、重复头、值里的空白都不动。
func TestWriteHTTPRequest_exactBytes(t *testing.T) {
	cases := []struct {
		name string
		req  Request
		want string
	}{
		{"缺省方法和版本", Request{Target: "/a"}, "GET /a HTTP/1.1\r\n\r\n"},
		{
			"头序重复头与空白原样保留",
			Request{Method: "POST", Target: "/p?q=1", Version: "HTTP/1.0", Headers: []Header{{"Host", "h"}, {"X-A", " v "}, {"x-a", "2"}, {"Content-Length", "3"}}, Body: []byte("abc")},
			"POST /p?q=1 HTTP/1.0\r\nHost: h\r\nX-A:  v \r\nx-a: 2\r\nContent-Length: 3\r\n\r\nabc",
		},
		{"Raw 优先且不补任何东西", Request{Method: "POST", Target: "/ignored", Headers: []Header{{"X", "1"}}, Raw: []byte("RAW\x00BYTES")}, "RAW\x00BYTES"},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		if err := writeHTTPRequest(&buf, c.req); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if buf.String() != c.want {
			t.Errorf("%s:\n得到 %q\n期望 %q", c.name, buf.String(), c.want)
		}
	}
}

// TestWriteHTTPResponse_exactBytes 应答按字节写出：原因短语缺省用标准文案，缺的 Content-Length 和 Connection 才补。
func TestWriteHTTPResponse_exactBytes(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		reason  string
		headers []Header
		body    string
		want    string
	}{
		{"200 默认", 200, "", nil, "hi", "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: keep-alive\r\n\r\nhi"},
		{"500 用标准原因短语", 500, "", nil, "", "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 0\r\nConnection: keep-alive\r\n\r\n"},
		{"未知状态码原因短语为空", 599, "", nil, "", "HTTP/1.1 599 \r\nContent-Length: 0\r\nConnection: keep-alive\r\n\r\n"},
		{"显式原因短语", 404, "Gone Away", nil, "", "HTTP/1.1 404 Gone Away\r\nContent-Length: 0\r\nConnection: keep-alive\r\n\r\n"},
		{
			"已有的 Content-Length 和 Connection 不重复补",
			200, "",
			[]Header{{"content-length", "5"}, {"Connection", "close"}, {"X-A", "1"}},
			"hello",
			"HTTP/1.1 200 OK\r\ncontent-length: 5\r\nConnection: close\r\nX-A: 1\r\n\r\nhello",
		},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		if err := writeHTTPResponse(&buf, c.status, c.reason, c.headers, []byte(c.body)); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if buf.String() != c.want {
			t.Errorf("%s:\n得到 %q\n期望 %q", c.name, buf.String(), c.want)
		}
	}
}

// TestDefaultRequestHeaders 补头规则：没有 Host 放最前，有体没有 Content-Length 放最后，已有的（不分大小写）不重复补，入参不被修改。
func TestDefaultRequestHeaders(t *testing.T) {
	cases := []struct {
		name    string
		in      []Header
		bodyLen int
		want    []Header
	}{
		{"全都缺", []Header{{"X", "1"}}, 3, []Header{{"Host", "h:1"}, {"X", "1"}, {"Content-Length", "3"}}},
		{"没有体不补 Content-Length", nil, 0, []Header{{"Host", "h:1"}}},
		{"已有小写 host 和 content-length", []Header{{"host", "other"}, {"content-length", "9"}}, 3, []Header{{"host", "other"}, {"content-length", "9"}}},
	}
	for _, c := range cases {
		orig := slices.Clone(c.in)
		got := defaultRequestHeaders(c.in, "h:1", c.bodyLen)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: 得到 %v, 期望 %v", c.name, got, c.want)
		}
		if !slices.Equal(c.in, orig) {
			t.Errorf("%s: 入参被修改成 %v", c.name, c.in)
		}
	}
}

// TestPrepareWireRequest 展开变量并补头；Raw 请求不补头；模板本身不被修改；未知变量报错。
func TestPrepareWireRequest(t *testing.T) {
	vars := newVarTable()
	vars.set("secret", "S")
	vars.set("host", "H")
	tmpl := Request{Target: "/a?secret={{secret}}", Headers: []Header{{"X-S", "{{secret}}"}}, Body: []byte("b={{secret}}")}
	got, err := prepareWireRequest(tmpl, vars, "127.0.0.1:80")
	if err != nil {
		t.Fatal(err)
	}
	want := Request{Target: "/a?secret=S", Headers: []Header{{"Host", "127.0.0.1:80"}, {"X-S", "S"}, {"Content-Length", "3"}}, Body: []byte("b=S")}
	if got.Target != want.Target || !slices.Equal(got.Headers, want.Headers) || string(got.Body) != string(want.Body) {
		t.Errorf("得到 %+v\n期望 %+v", got, want)
	}
	if tmpl.Target != "/a?secret={{secret}}" || tmpl.Headers[0].Value != "{{secret}}" || string(tmpl.Body) != "b={{secret}}" {
		t.Errorf("模板被修改: %+v", tmpl)
	}
	raw, err := prepareWireRequest(Request{Raw: []byte("GET /{{host}} HTTP/1.1\r\n\r\n")}, vars, "127.0.0.1:80")
	if err != nil || string(raw.Raw) != "GET /H HTTP/1.1\r\n\r\n" || len(raw.Headers) != 0 {
		t.Errorf("Raw 请求: %+v, 错误 %v", raw, err)
	}
	if _, err := prepareWireRequest(Request{Target: "/{{nope}}"}, vars, "h"); err == nil || err.Error() != `未知变量 "nope"` {
		t.Errorf("未知变量的错误 = %v", err)
	}
}
