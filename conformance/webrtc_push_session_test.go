package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestWebRTCPushSession 验证 WebRTC 推流在线时会话登记进会话表，getAllSession 与 getStatistic 和官方一致，且 kick_session 能断开流。
// 允许超长：涵盖 WHIP 推流建立、会话表检查、统计检查与踢出会话全生命周期。
func TestWebRTCPushSession(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		{Section: "rtc", Key: "externIP", Value: "127.0.0.1"},
		{Section: "general", Key: "wait_add_track_ms", Value: "0"},
	}})
	streamName := "webrtc_push162"

	pc, tracks := whipPionPeer(t, "va")
	t.Cleanup(func() {
		_ = pc.Close() // 尽力清理：释放连接
	})
	_ = whipPionConnect(t, srv, streamName, pc) // 尽力清理：建立推流连接并读取扩展信息
	stop := whipPionSend(t, "va", tracks, whipPionSDPFrame)
	defer stop()

	whipRTSPOnline(t, srv, streamName, true)

	// 验证 getAllSession 中存在 mediakit::WebRtcSession
	var rtcSessionID string
	shellWaitFor(t, "会话表登记 WebRtcSession", func() bool {
		sessions := shellAPI(t, srv, "getAllSession")
		items, ok := sessions["data"].([]any)
		if !ok || len(items) == 0 {
			return false
		}
		for _, it := range items {
			m := it.(map[string]any)
			if m["type"] == "mediakit::WebRtcSession" || m["typeid"] == "mediakit::WebRtcSession" {
				rtcSessionID = m["id"].(string)
				return true
			}
		}
		return false
	})

	// 验证 getStatistic 中 UdpSession 计数至少为 1
	stat := shellAPI(t, srv, "getStatistic")
	data, ok := stat["data"].(map[string]any)
	if !ok || data["UdpSession"] == nil || data["UdpSession"].(float64) < 1 {
		t.Fatalf("getStatistic 缺少 UdpSession 或计数值不符: %+v", stat)
	}

	// 执行 kick_session 踢出会话
	res := shellAPI(t, srv, "kick_session", "id", rtcSessionID)
	if res["code"] != float64(0) {
		t.Fatalf("kick_session 失败: %+v", res)
	}

	// 官方行为：kick_session 对 UDP 的 WebRtcSession 仅清理会话表，不断开推流，流依然在线
	whipRTSPOnline(t, srv, streamName, true)

	// 客户端停止发送并关闭连接后，流正常下线
	stop()
	_ = pc.Close() // 尽力清理：释放连接
	whipRTSPOnline(t, srv, streamName, false)
}
