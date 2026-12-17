package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestHTTP_notFound 比对 404 页的响应头顺序与 Date 内置规则。
func TestHTTP_notFound(t *testing.T) {
	harness.PendingGo(t, "ZLM-60", "实现 404 页后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{})
	c.HTTP(harness.Request{Method: "GET", Target: "/not_exist_path", Headers: []harness.Header{{Name: "Host", Value: "{{host}}"}}})
}

// TestHTTP_optionsCORS 比对 OPTIONS 预检返回的跨域相关响应头。
func TestHTTP_optionsCORS(t *testing.T) {
	harness.PendingGo(t, "ZLM-59", "实现 OPTIONS CORS 后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{})
	c.HTTP(harness.Request{
		Method: "OPTIONS", Target: "/index/api/getApiList",
		Headers: []harness.Header{{Name: "Host", Value: "{{host}}"}, {Name: "Origin", Value: "http://example.com"}},
	})
}
