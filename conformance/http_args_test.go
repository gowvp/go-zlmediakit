package conformance

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// hostHeader 返回只含 Host 的请求头，各 HTTP 核心用例共用。
func hostHeader(extra ...harness.Header) []harness.Header {
	return append([]harness.Header{{Name: "Host", Value: "{{host}}"}}, extra...)
}

// pctEncodeAll 把每个字节都写成 %XX，用来验证百分号解码后参数值不变。
func pctEncodeAll(s string) string {
	var b strings.Builder
	for i := range len(s) {
		fmt.Fprintf(&b, "%%%02X", s[i])
	}
	return b.String()
}

// argCase 是一个 URL 参数写法：query 里 {{secret}} 和 {{secretPct}} 会被展开。
type argCase struct {
	name   string
	query  string
	reject bool // 官方版把这种写法判为 secret 错误（-100 且带随机 cookie）
}

// urlArgCases 是 URL 参数的 14 种写法；官方版按「键不区分大小写、值最后一个为准、键不解码、值解码」处理，
// 用 secret 校验结果（成功或 -100）把解析结果暴露出来。
var urlArgCases = []argCase{
	{"plain", "secret={{secret}}", false},
	{"keyUpper", "SECRET={{secret}}", false},
	{"duplicateLastWins", "secret=bad&secret={{secret}}", false},
	{"duplicateFirstOnly", "secret={{secret}}&secret=bad", true},
	{"percentEncodedValue", "secret={{secretPct}}", false},
	{"percentEncodedKey", "%73ecret={{secret}}", true},
	{"trailingPercent", "secret={{secret}}%", true},
	{"invalidPercent", "secret={{secret}}%zz", true},
	{"emptyPairs", "&&secret={{secret}}&&x=1&", false},
	{"plusIsSpace", "secret=+{{secret}}", true},
	{"percentSpacePrefix", "secret=%20{{secret}}", true},
	{"fragmentStaysInValue", "secret={{secret}}#frag", true},
	{"chineseExtraArg", "secret={{secret}}&x=%E4%B8%AD%E6%96%87", false},
	{"keyWithEncodedSpace", "secret%20={{secret}}", true},
}

// TestHTTP_urlArgs 用 version 接口的 secret 校验比对 URL 参数解析：每种写法官方版是通过还是 -100。
func TestHTTP_urlArgs(t *testing.T) {
	harness.PendingGo(t, "ZLM-57", "实现 version 与 secret 校验后删除本行")
	for _, tc := range urlArgCases {
		t.Run(tc.name, func(t *testing.T) {
			c := harness.NewCase(t, harness.CaseOptions{Name: "TestHTTP_urlArgs_" + tc.name})
			secret := c.Server().Secret()
			c.SetVar("secretPct", pctEncodeAll(secret))
			rules := apiCommonRules()
			if tc.reject {
				rules = append(rules, wrongSecretRules()...)
			}
			c.HTTP(harness.Request{Method: "GET", Target: "/index/api/version?" + tc.query, Headers: hostHeader()}, rules...)
		})
	}
}

// formCase 是一个表单提交写法：请求体、Content-Type，以及官方版是否判为 secret 错误。
type formCase struct {
	name        string
	body        string
	contentType string
	url         string
	reject      bool
}

// formCases 是表单提交的几种写法：只有 Content-Type 以 application/x-www-form-urlencoded 开头（区分大小写）时才解析请求体，
// URL 里的同名参数覆盖请求体里的；值同样做百分号解码（+ 变空格）。
var formCases = []formCase{
	{"bodySecret", "secret={{secret}}", "application/x-www-form-urlencoded", "/index/api/version", false},
	{"bodySecretWithCharset", "secret={{secret}}", "application/x-www-form-urlencoded; charset=utf-8", "/index/api/version", false},
	{"bodySecretPercentEncoded", "secret={{secretPct}}", "application/x-www-form-urlencoded", "/index/api/version", false},
	{"urlOverridesBody", "secret=bad", "application/x-www-form-urlencoded", "/index/api/version?secret={{secret}}", false},
	{"bodyOverriddenByBadUrl", "secret={{secret}}", "application/x-www-form-urlencoded", "/index/api/version?secret=bad", true},
	{"noContentType", "secret={{secret}}", "", "/index/api/version", true},
	{"uppercaseContentType", "secret={{secret}}", "Application/X-WWW-Form-Urlencoded", "/index/api/version", true},
	{"plusInBodyIsSpace", "secret=+{{secret}}", "application/x-www-form-urlencoded", "/index/api/version", true},
	{"multipartIgnored", "secret={{secret}}", "multipart/form-data; boundary=x", "/index/api/version", true},
}

// TestHTTP_formArgs 比对 POST 表单提交：请求体里的参数能被接口读到（用 version 的 secret 校验观察）。
func TestHTTP_formArgs(t *testing.T) {
	harness.PendingGo(t, "ZLM-57", "实现 version 与 secret 校验后删除本行")
	for _, tc := range formCases {
		t.Run(tc.name, func(t *testing.T) {
			c := harness.NewCase(t, harness.CaseOptions{Name: "TestHTTP_formArgs_" + tc.name})
			c.SetVar("secretPct", pctEncodeAll(c.Server().Secret()))
			headers := hostHeader()
			if tc.contentType != "" {
				headers = append(headers, harness.Header{Name: "Content-Type", Value: tc.contentType})
			}
			rules := apiCommonRules()
			if tc.reject {
				rules = append(rules, wrongSecretRules()...)
			}
			c.HTTP(harness.Request{Method: "POST", Target: tc.url, Headers: headers, Body: []byte(tc.body)}, rules...)
		})
	}
}
