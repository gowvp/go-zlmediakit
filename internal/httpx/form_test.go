package httpx

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// formArgCases 是 TestFormArgs 的用例：Content-Type、请求体，以及期望解析出的参数个数和 secret 的值。
var formArgCases = []struct {
	name, contentType, body string
	wantLen                 int
	wantSecret              string
}{
	{"form", "application/x-www-form-urlencoded", "secret=a%20b+c&x=1", 2, "a b c"},
	{"formWithCharset", "application/x-www-form-urlencoded; charset=utf-8", "secret=v", 1, "v"},
	{"upperCase", "Application/X-WWW-Form-Urlencoded", "secret=v", 0, ""},
	{"json", "application/json", `{"secret":"v"}`, 0, ""},
	{"multipart", "multipart/form-data; boundary=x", "secret=v", 0, ""},
	{"none", "", "secret=v", 0, ""},
	{"emptyBody", "application/x-www-form-urlencoded", "", 0, ""},
}

// TestFormArgs 核对表单提交的请求体解析：只有 Content-Type 以 application/x-www-form-urlencoded 开头（区分大小写）才解析，
// 值做百分号解码，其他类型得到空参数集。
func TestFormArgs(t *testing.T) {
	for _, tc := range formArgCases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(tc.body))
			if tc.contentType != "" {
				r.Header.Set("Content-Type", tc.contentType)
			}
			a, err := FormArgs(r)
			if err != nil {
				t.Fatalf("FormArgs: %v", err)
			}
			got, ok := a.Get("secret")
			if len(a) != tc.wantLen || got != tc.wantSecret || ok != (tc.wantSecret != "") {
				t.Fatalf("得到 %#v，想要 %d 个、secret=%q", a, tc.wantLen, tc.wantSecret)
			}
		})
	}
}

// errBody 是一个读取时必定失败的请求体，用来验证 FormArgs 会把读取错误返回给调用方。
type errBody struct{}

// Read 总是返回错误。
func (errBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// Close 什么也不做。
func (errBody) Close() error { return nil }

// TestFormArgsReadError 核对读请求体失败（如客户端中途断开）时返回错误而不是吞掉。
func TestFormArgsReadError(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/x", nil)
	r.Header.Set("Content-Type", formContentType)
	r.Body = errBody{}
	if _, err := FormArgs(r); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("想要 ErrUnexpectedEOF，得到 %v", err)
	}
}
