package conformance

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
	pion "github.com/pion/webrtc/v4"
)

// TestWebRTCTCP 只允许主动 TCP 连接，必须通过实际选中的候选对收到完整的 H264 帧。
func TestWebRTCTCP(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0"), hlsOverlay("rtc", "preferred_tcp", "1"))
	rtcPublisher(t, c)
	var se pion.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeTCP4})
	r := rtcConnect(t, c, pion.WithSettingEngine(se))
	video := rtcCapture(t, r)
	pair, err := r.pc.GetReceivers()[0].Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil || pair.Remote.Protocol != pion.ICEProtocolTCP || int(pair.Remote.Port) != c.Server().Ports().RTCTCP {
		t.Fatalf("没有从 rtc.tcpPort 收到媒体 %v %v", pair, err)
	}
	c.Doc("video", func(harness.Server) (any, error) { return video, nil })
}

// TestWebRTCProxyLive 在服务内通过回环 WHEP 拉流，只有独立代理名能解码才算建立传输。
// 允许超长：同一条真实连接连续验证添加、查询、解码与删除。
func TestWebRTCProxyLive(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := rtcCase(t, nil, hlsOverlay("general", "wait_add_track_ms", "0"), hlsOverlay("rtc", "tcpPort", "0"))
	srv := c.Server()
	proxyCamera(t, srv, "rtmp")
	raw := fmt.Sprintf("webrtc://127.0.0.1:%d/live/camerartmp", srv.Ports().HTTP)
	key := "__defaultVhost__/live/pullrtc"
	add := shellAPI(t, srv, "addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", "pullrtc", "url", raw, "enable_hls", "0", "retry_count", "0")
	if add["code"] != float64(0) {
		t.Fatal(add)
	}
	info := shellAPI(t, srv, "getWebrtcProxyPlayerInfo", "key", key)
	data, ok := info["data"].(map[string]any)
	if !ok || data["stream_key"] != key || info["code"] != float64(0) {
		t.Fatal(info)
	}
	if id, ok := data["transport_id"].(string); !ok || id == "" {
		t.Fatal(info)
	}
	ice, ok := data["ice_checklists"].(map[string]any)
	if !ok {
		t.Fatal(info)
	}
	pair, ok := ice["selected_pair"].(map[string]any)
	if !ok || !strings.HasSuffix(fmt.Sprint(pair["remote_addr"]), fmt.Sprintf(":%d", srv.Ports().RTCUDP)) {
		t.Fatal(info)
	}
	// 会话 ID 随机生成，容器网卡数和候选地址由运行环境决定。逐项核对数组大小和实际选中端口。
	for _, name := range []string{"checklists", "local_candidates", "remote_candidates"} {
		list, ok := ice[name].([]any)
		if !ok || len(list) == 0 || float64(len(list)) != ice[name+"_count"] {
			t.Fatal(info)
		}
	}
	whipDoc(c, "transport", []any{info["code"], info["msg"], data["stream_key"], data["role"], data["signaling_protocol"], data["dtls_state"], data["has_answer_sdp"], data["has_offer_sdp"], data["srtp_recv_ready"], data["srtp_send_ready"], ice["ice_state"]})
	proxyDecode(t, srv, "pullrtc")
	del := shellAPI(t, srv, "delStreamProxy", "key", key)
	whipDoc(c, "proxy", []any{add, del, shellAPI(t, srv, "getWebrtcProxyPlayerInfo", "key", key)})
}

// TestWebRTCProxyPush 复用已发布的 RTSP 源，验证 WHIP 发布后在新流名下能解码关键帧。
// 允许超长：使用原始代理键，在一次会话内完成推送、媒体校验和注销。
func TestWebRTCProxyPush(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := rtcCase(t, nil, hlsOverlay("general", "wait_add_track_ms", "0"), hlsOverlay("rtc", "tcpPort", "0"))
	srv := c.Server()
	proxyCamera(t, srv, "rtsp")
	raw := fmt.Sprintf("webrtc://127.0.0.1:%d/live/pushrtc", srv.Ports().HTTP)
	add := shellAPI(t, srv, "addStreamPusherProxy", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", "camerartsp", "dst_url", raw, "retry_count", "0")
	data, ok := add["data"].(map[string]any)
	if !ok || add["code"] != float64(0) {
		t.Fatal(add)
	}
	key, ok := data["key"].(string)
	if !ok || key == "" {
		t.Fatal(add)
	}
	shellWaitFor(t, "WHIP 发布成功", func() bool { return streamOnline(srv, "pushrtc") })
	// 源端在容器内环回，读端在宿主机，协商下一条连接前公布映射的地址。
	shellSetConfig(t, srv, map[string]string{"rtc.externIP": "127.0.0.1"})
	// 实时编码器会把一帧拆成多个 slice，按 ffprobe 识别的首个关键帧核对尺寸。
	video := rtcLayerRead(t, c, "pushrtc")
	path := filepath.Join(t.TempDir(), "push.h264")
	if err := os.WriteFile(path, video, 0600); err != nil {
		t.Fatal(err)
	}
	media, err := probe.Run(t.Context(), path, probe.Options{})
	if err != nil || len(media.Packets) == 0 || !media.Packets[0].Key || len(media.Streams) != 1 || media.Streams[0].Width != 320 || media.Streams[0].Height != 240 {
		t.Fatal(err, media)
	}
	del := shellAPI(t, srv, "delStreamPusherProxy", "key", key)
	// 代理键包含每次分配的目标端口摘要，使用实际返回的键删除验证其有效性。
	whipDoc(c, "push", []any{add["code"], del})
}

// TestWebRTCProxyOther 通过正常代理表查询一条真实的非 RTC 连接，区分已存在的其他协议和未知键。
func TestWebRTCProxyOther(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := rtcCase(t, nil)
	srv := c.Server()
	raw, camera := proxyCamera(t, srv, "rtmp")
	add := shellAPI(t, srv, "addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", "plain", "url", raw, "retry_count", "0", "enable_hls", "0")
	if add["code"] != float64(0) {
		t.Fatal(add, camera.Logs())
	}
	key := "__defaultVhost__/live/plain"
	whipDoc(c, "plain", shellAPI(t, srv, "getWebrtcProxyPlayerInfo", "key", key))
	if del := shellAPI(t, srv, "delStreamProxy", "key", key); del["code"] != float64(0) {
		t.Fatal(del)
	}
}
