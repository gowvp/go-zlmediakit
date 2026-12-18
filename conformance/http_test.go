package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios"
)

// TestHTTP_notFound 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_notFound(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_notFound")
}

// TestHTTP_headNotFound 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_headNotFound(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_headNotFound")
}

// TestHTTP_postNotFound 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_postNotFound(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_postNotFound")
}

// TestHTTP_putNotFound 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_putNotFound(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_putNotFound")
}

// TestHTTP_deleteNotFound 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_deleteNotFound(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_deleteNotFound")
}

// TestHTTP_methodLowercase 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_methodLowercase(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_methodLowercase")
}

// TestHTTP_methodTrace 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_methodTrace(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_methodTrace")
}

// TestHTTP_methodPatch 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_methodPatch(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_methodPatch")
}

// TestHTTP_chunkedBody 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_chunkedBody(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_chunkedBody")
}

// TestHTTP_chunkedWithLength 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_chunkedWithLength(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_chunkedWithLength")
}

// TestHTTP_connectionClose 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_connectionClose(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_connectionClose")
}

// TestHTTP_expectContinue 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_expectContinue(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_expectContinue")
}

// TestHTTP_keepAliveManyRequests 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_keepAliveManyRequests(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_keepAliveManyRequests")
}

// TestWS_plainPathWithKey 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_plainPathWithKey(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestWS_plainPathWithKey")
}

// TestWS_missingKey 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_missingKey(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestWS_missingKey")
}

// TestWS_emptyKey 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_emptyKey(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestWS_emptyKey")
}

// TestWS_badVersion 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_badVersion(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestWS_badVersion")
}

// TestWS_keyOnly 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_keyOnly(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestWS_keyOnly")
}

// TestWS_protocolEchoed 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_protocolEchoed(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestWS_protocolEchoed")
}

// TestWS_lowercaseHeaderNames 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_lowercaseHeaderNames(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestWS_lowercaseHeaderNames")
}

// TestWS_postWithKey 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_postWithKey(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestWS_postWithKey")
}

// TestHTTP_http10 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_http10(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestHTTP_http10")
}

// TestWS_keyIsNotBase64 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_keyIsNotBase64(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "MediaServer 入口启动 HTTP 服务后删除本行")
	scenarios.Run(t, "TestWS_keyIsNotBase64")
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
