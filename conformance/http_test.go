package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios"
)

// TestHTTP_notFound 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_notFound(t *testing.T) {
	scenarios.Run(t, "TestHTTP_notFound")
}

// TestHTTP_headNotFound 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_headNotFound(t *testing.T) {
	scenarios.Run(t, "TestHTTP_headNotFound")
}

// TestHTTP_postNotFound 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_postNotFound(t *testing.T) {
	scenarios.Run(t, "TestHTTP_postNotFound")
}

// TestHTTP_putNotFound 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_putNotFound(t *testing.T) {
	scenarios.Run(t, "TestHTTP_putNotFound")
}

// TestHTTP_deleteNotFound 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_deleteNotFound(t *testing.T) {
	scenarios.Run(t, "TestHTTP_deleteNotFound")
}

// TestHTTP_methodLowercase 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_methodLowercase(t *testing.T) {
	scenarios.Run(t, "TestHTTP_methodLowercase")
}

// TestHTTP_methodTrace 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_methodTrace(t *testing.T) {
	scenarios.Run(t, "TestHTTP_methodTrace")
}

// TestHTTP_methodPatch 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_methodPatch(t *testing.T) {
	scenarios.Run(t, "TestHTTP_methodPatch")
}

// TestHTTP_chunkedBody 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_chunkedBody(t *testing.T) {
	scenarios.Run(t, "TestHTTP_chunkedBody")
}

// TestHTTP_chunkedWithLength 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_chunkedWithLength(t *testing.T) {
	scenarios.Run(t, "TestHTTP_chunkedWithLength")
}

// TestHTTP_connectionClose 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_connectionClose(t *testing.T) {
	scenarios.Run(t, "TestHTTP_connectionClose")
}

// TestHTTP_expectContinue 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_expectContinue(t *testing.T) {
	scenarios.Run(t, "TestHTTP_expectContinue")
}

// TestHTTP_keepAliveManyRequests 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_keepAliveManyRequests(t *testing.T) {
	scenarios.Run(t, "TestHTTP_keepAliveManyRequests")
}

// TestWS_plainPathWithKey 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_plainPathWithKey(t *testing.T) {
	scenarios.Run(t, "TestWS_plainPathWithKey")
}

// TestWS_missingKey 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_missingKey(t *testing.T) {
	scenarios.Run(t, "TestWS_missingKey")
}

// TestWS_emptyKey 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_emptyKey(t *testing.T) {
	scenarios.Run(t, "TestWS_emptyKey")
}

// TestWS_badVersion 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_badVersion(t *testing.T) {
	scenarios.Run(t, "TestWS_badVersion")
}

// TestWS_keyOnly 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_keyOnly(t *testing.T) {
	scenarios.Run(t, "TestWS_keyOnly")
}

// TestWS_protocolEchoed 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_protocolEchoed(t *testing.T) {
	scenarios.Run(t, "TestWS_protocolEchoed")
}

// TestWS_lowercaseHeaderNames 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_lowercaseHeaderNames(t *testing.T) {
	scenarios.Run(t, "TestWS_lowercaseHeaderNames")
}

// TestWS_postWithKey 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_postWithKey(t *testing.T) {
	scenarios.Run(t, "TestWS_postWithKey")
}

// TestHTTP_http10 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_http10(t *testing.T) {
	scenarios.Run(t, "TestHTTP_http10")
}

// TestHTTP_http10TwoRequests 的用例说明见 scenarios 包里同名用例；只对官方版录制金样。
// Go 版（标准库）对 HTTP/1.0 请求回完就断开连接，同连接发不出第二个请求，这是
// docs/deviations.md「HTTP/1.0 与要求关闭的请求」已登记的永久差异，不是待实现的功能，
// 所以不用 PendingGo（它表示某张卡做完后要去掉），而是对 Go 目标直接跳过；
// Go 版的真实行为由 internal/httpx/server_test.go 的 TestHTTP10SecondRequestFindsEOF 断言。
func TestHTTP_http10TwoRequests(t *testing.T) {
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target == harness.TargetGo {
		t.Skip("已登记的永久差异：Go 版 HTTP/1.0 回完即断开连接（docs/deviations.md「HTTP/1.0 与要求关闭的请求」）")
	}
	scenarios.Run(t, "TestHTTP_http10TwoRequests")
}

// TestHTTP_headTwoRequests 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestHTTP_headTwoRequests(t *testing.T) {
	scenarios.Run(t, "TestHTTP_headTwoRequests")
}

// TestWS_keyIsNotBase64 的用例说明见 scenarios 包里同名用例；官方版录制，Go 版比对同一份金样。
func TestWS_keyIsNotBase64(t *testing.T) {
	scenarios.Run(t, "TestWS_keyIsNotBase64")
}

// TestHTTP_optionsCORS 比对 OPTIONS 预检返回的跨域相关响应头。
func TestHTTP_optionsCORS(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{})
	c.HTTP(harness.Request{
		Method: "OPTIONS", Target: "/index/api/getApiList",
		Headers: []harness.Header{{Name: "Host", Value: "{{host}}"}, {Name: "Origin", Value: "http://example.com"}},
	})
}
