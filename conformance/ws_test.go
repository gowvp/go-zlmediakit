package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// wsKey 是 RFC 6455 示例里的 Sec-WebSocket-Key，对应的 Accept 是 s3pPLMBiTxaQ9kYGzzhZRbK+xOo=。
const wsKey = "dGhlIHNhbXBsZSBub25jZQ=="

// wsUpgradeHeaders 返回一组标准的 WebSocket 升级请求头，extra 里的头追加在后面。
func wsUpgradeHeaders(extra ...harness.Header) []harness.Header {
	h := []harness.Header{
		{Name: "Host", Value: "{{host}}"},
		{Name: "Upgrade", Value: "websocket"},
		{Name: "Connection", Value: "Upgrade"},
		{Name: "Sec-WebSocket-Version", Value: "13"},
	}
	return append(h, extra...)
}

// wsGet 发一条 GET 请求并记录响应；调用它的用例自己写 PendingGo（参数必须是字符串字面量）。
func wsGet(t *testing.T, target string, headers []harness.Header) {
	t.Helper()
	c := harness.NewCase(t, harness.CaseOptions{})
	c.HTTP(harness.Request{Method: "GET", Target: target, Headers: headers})
}

// TestWS_plainPathWithKey 普通路径带 Sec-WebSocket-Key：官方版回 501，响应头里带升级相关的头。
func TestWS_plainPathWithKey(t *testing.T) {
	harness.PendingGo(t, "ZLM-60", "HTTP 核心接入 internal/wsx 的握手判断后删除本行")
	wsGet(t, "/ws_not_supported", wsUpgradeHeaders(harness.Header{Name: "Sec-WebSocket-Key", Value: wsKey}))
}

// TestWS_missingKey 缺 Sec-WebSocket-Key：不当作 WebSocket，按普通 GET 处理（404）。
func TestWS_missingKey(t *testing.T) {
	harness.PendingGo(t, "ZLM-60", "HTTP 核心接入 internal/wsx 的握手判断后删除本行")
	wsGet(t, "/ws_not_supported", wsUpgradeHeaders())
}

// TestWS_emptyKey Sec-WebSocket-Key 为空：同样按普通 GET 处理。
func TestWS_emptyKey(t *testing.T) {
	harness.PendingGo(t, "ZLM-60", "HTTP 核心接入 internal/wsx 的握手判断后删除本行")
	wsGet(t, "/ws_not_supported", wsUpgradeHeaders(harness.Header{Name: "Sec-WebSocket-Key", Value: ""}))
}

// TestWS_badVersion Sec-WebSocket-Version 不是 13：官方版不检查版本，仍按 WebSocket 处理。
func TestWS_badVersion(t *testing.T) {
	harness.PendingGo(t, "ZLM-60", "HTTP 核心接入 internal/wsx 的握手判断后删除本行")
	h := []harness.Header{
		{Name: "Host", Value: "{{host}}"},
		{Name: "Upgrade", Value: "websocket"},
		{Name: "Connection", Value: "Upgrade"},
		{Name: "Sec-WebSocket-Version", Value: "8"},
		{Name: "Sec-WebSocket-Key", Value: wsKey},
	}
	wsGet(t, "/ws_not_supported", h)
}

// TestWS_keyOnly 只有 Sec-WebSocket-Key、没有 Upgrade 和 Connection 头：官方版仍按 WebSocket 处理。
func TestWS_keyOnly(t *testing.T) {
	harness.PendingGo(t, "ZLM-60", "HTTP 核心接入 internal/wsx 的握手判断后删除本行")
	wsGet(t, "/ws_not_supported", []harness.Header{{Name: "Host", Value: "{{host}}"}, {Name: "Sec-WebSocket-Key", Value: wsKey}})
}

// TestWS_keyIsNotBase64 Sec-WebSocket-Key 不是合法的 base64：官方版照样用原文计算 Accept。
func TestWS_keyIsNotBase64(t *testing.T) {
	harness.PendingGo(t, "ZLM-60", "HTTP 核心接入 internal/wsx 的握手判断后删除本行")
	wsGet(t, "/ws_not_supported", wsUpgradeHeaders(harness.Header{Name: "Sec-WebSocket-Key", Value: "not base64 \u4e2d\u6587!"}))
}

// TestWS_protocolEchoed Sec-WebSocket-Protocol 的整段值原样回显，不挑选子协议。
func TestWS_protocolEchoed(t *testing.T) {
	harness.PendingGo(t, "ZLM-60", "HTTP 核心接入 internal/wsx 的握手判断后删除本行")
	wsGet(t, "/ws_not_supported", wsUpgradeHeaders(
		harness.Header{Name: "Sec-WebSocket-Key", Value: wsKey},
		harness.Header{Name: "Sec-WebSocket-Protocol", Value: "chat, superchat"},
	))
}

// TestWS_lowercaseHeaderNames 请求头名全小写也能识别（头名不区分大小写）。
func TestWS_lowercaseHeaderNames(t *testing.T) {
	harness.PendingGo(t, "ZLM-60", "HTTP 核心接入 internal/wsx 的握手判断后删除本行")
	wsGet(t, "/ws_not_supported", []harness.Header{
		{Name: "Host", Value: "{{host}}"},
		{Name: "upgrade", Value: "websocket"},
		{Name: "connection", Value: "Upgrade"},
		{Name: "sec-websocket-key", Value: wsKey},
	})
}

// TestWS_liveFlvWithoutStream 直播路径（.live.flv）带 key 但没有这路流：官方版不等查流结果，先回 101，
// 之后查不到流才在 WebSocket 连接上发 CLOSE 帧（状态码 404，原因 unknown reason）；黑盒只能看到 101 这一步，CLOSE 帧留给 ZLM-41。
func TestWS_liveFlvWithoutStream(t *testing.T) {
	harness.PendingGo(t, "ZLM-41", "直播路径判断与 101 响应接入后删除本行")
	wsGet(t, "/live/not_exist.live.flv", wsUpgradeHeaders(harness.Header{Name: "Sec-WebSocket-Key", Value: wsKey}))
}

// TestWS_postWithKey 只有 GET 才判断 WebSocket：POST 带 key 按普通 POST 处理。
func TestWS_postWithKey(t *testing.T) {
	harness.PendingGo(t, "ZLM-60", "HTTP 核心接入 internal/wsx 的握手判断后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{})
	c.HTTP(harness.Request{
		Method: "POST", Target: "/ws_not_supported",
		Headers: wsUpgradeHeaders(harness.Header{Name: "Sec-WebSocket-Key", Value: wsKey}, harness.Header{Name: "Content-Length", Value: "0"}),
	})
}
