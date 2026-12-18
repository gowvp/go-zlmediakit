package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestWS_liveFlvWithoutStream 直播路径（.live.flv）带 key 但没有这路流：官方版不等查流结果，先回 101，
// 之后查不到流才在 WebSocket 连接上发 CLOSE 帧（状态码 404，原因 unknown reason）；黑盒只能看到 101 这一步，CLOSE 帧留给 ZLM-41。
func TestWS_liveFlvWithoutStream(t *testing.T) {
	harness.PendingGo(t, "ZLM-41", "直播路径判断与 101 响应接入后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{})
	c.HTTP(harness.Request{Method: "GET", Target: "/live/not_exist.live.flv", Headers: []harness.Header{
		{Name: "Host", Value: "{{host}}"},
		{Name: "Upgrade", Value: "websocket"},
		{Name: "Connection", Value: "Upgrade"},
		{Name: "Sec-WebSocket-Version", Value: "13"},
		{Name: "Sec-WebSocket-Key", Value: "dGhlIHNhbXBsZSBub25jZQ=="},
	}})
}
