package conformance

import (
	"crypto/rand"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestRTCP2PPolicy 在独立的主被叫进程检查真实选中链路，没有中继时不能退回直连。
func TestRTCP2PPolicy(t *testing.T) {
	harness.RequireFFmpeg(t)
	t.Run("RemoteRelay", p2pRemoteRelay)
	for _, tc := range []struct {
		name, policy string
		turn         bool
	}{
		{"Relay", "1", true}, {"Direct", "2", true}, {"All", "0", true}, {"NoRelay", "1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			overlays := []harness.ConfigOverlay{
				hlsOverlay("general", "wait_add_track_ms", "0"), hlsOverlay("protocol", "continue_push_ms", "0"),
				hlsOverlay("rtc", "iceTransportPolicy", tc.policy),
				hlsOverlay("rtc", "iceUfrag", rand.Text()), hlsOverlay("rtc", "icePwd", rand.Text()),
			}
			host := harness.StartServer(t, harness.StartOptions{EnableSignaling: true, EnableTURN: tc.turn, ExtraOverlays: overlays})
			caller := harness.StartServer(t, harness.StartOptions{ExtraOverlays: overlays})
			p := p2pRegister(t, host, caller, false)
			proxyCamera(t, host, "rtsp")
			got := p.pull(t, p2pOptions)
			if !tc.turn {
				if got["code"] != float64(-1) || streamOnline(caller, "relay") {
					t.Fatalf("没有中继时代理不应上线，code=%v", got["code"])
				}
				p.members(t, 0)
				return
			}
			if got["code"] != float64(0) {
				t.Fatalf("拉流失败，code=%v", got["code"])
			}
			key := got["data"].(map[string]any)["key"].(string)
			p.checkPolicy(t, key, tc.policy)
			p.verifyRelayMedia(t, key)
		})
	}
}

// p2pRemoteRelay 让被叫先取得 TURN，随后停止给主叫下发端口，确保直连可用时仍选远端中继。
func p2pRemoteRelay(t *testing.T) {
	common := []harness.ConfigOverlay{
		hlsOverlay("general", "wait_add_track_ms", "0"), hlsOverlay("protocol", "continue_push_ms", "0"),
		hlsOverlay("rtc", "iceUfrag", rand.Text()), hlsOverlay("rtc", "icePwd", rand.Text()),
	}
	host := harness.StartServer(t, harness.StartOptions{EnableSignaling: true, EnableTURN: true, ExtraOverlays: append(common, hlsOverlay("rtc", "iceTransportPolicy", "0"))})
	caller := harness.StartServer(t, harness.StartOptions{ExtraOverlays: append(common, hlsOverlay("rtc", "iceTransportPolicy", "1"))})
	p := p2pRegister(t, host, caller, false)
	if updated := shellAPI(t, host, "setServerConfig", "rtc.icePort", "0"); updated["code"] != float64(0) {
		t.Fatalf("热更新失败，code=%v", updated["code"])
	}
	cfg := shellAPI(t, host, "getServerConfig")["data"].([]any)[0].(map[string]any)
	if cfg["rtc.icePort"] != "0" || cfg["rtc.iceTransportPolicy"] != "0" {
		t.Fatal("被叫策略或新注册端口不符")
	}
	proxyCamera(t, host, "rtsp")
	got := p.pull(t, p2pOptions)
	if got["code"] != float64(0) {
		t.Fatalf("单端中继拉流失败，code=%v", got["code"])
	}
	key := got["data"].(map[string]any)["key"].(string)
	if local, remote := p.checkPolicy(t, key, "1"); local || !remote {
		t.Fatal("实际选中的不是被叫中继")
	}
	p2pDecode(t, caller, "relay", 1)
	p2pDelete(t, caller, "delStreamProxy", key)
	p.members(t, 0)
	shellWaitFor(t, "单端中继输出注销", func() bool { return !streamOnline(caller, "relay") })
}

// checkPolicy 只记录已选候选类型，地址、端口和 ICE 凭据都由本次会话生成。
func (p p2pPair) checkPolicy(t *testing.T, key, policy string) (bool, bool) {
	t.Helper()
	info := shellAPI(t, p.caller, "getWebrtcProxyPlayerInfo", "key", key)
	data, _ := info["data"].(map[string]any)
	checks, _ := data["ice_checklists"].(map[string]any)
	pair, _ := checks["selected_pair"].(map[string]any)
	raw, _ := pair["candidate_pair"].(string)
	left, right, ok := strings.Cut(strings.ToLower(raw), " <-> ")
	if !ok || left == "" || right == "" || data["dtls_state"] != "connected" {
		t.Fatalf("未取得已连接的候选对，code=%v，DTLS=%v", info["code"], data["dtls_state"])
	}
	local, remote := strings.Contains(left, "relay"), strings.Contains(right, "relay")
	t.Logf("选中候选对，本端中继 %t，对端中继 %t", local, remote)
	if policy == "1" && !local && !remote || policy == "2" && (local || remote) {
		t.Fatal("实际链路违背 ICE 策略")
	}
	return local, remote
}

// verifyRelayMedia 用同一策略同时推拉，分别在两端解码，删除后检查代理输出注销。
func (p p2pPair) verifyRelayMedia(t *testing.T, key string) {
	t.Helper()
	proxyCamera(t, p.caller, "rtsp")
	push := shellAPI(t, p.caller, "addStreamPusherProxy", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", "camerartsp", "dst_url", p.raw+"pushed?"+p2pOptions, "retry_count", "0", "timeout_sec", "5")
	if push["code"] != float64(0) {
		t.Fatalf("推流失败，code=%v", push["code"])
	}
	p.members(t, 2)
	p2pDecode(t, p.caller, "relay", 1)
	p2pDecode(t, p.host, "pushed", 1)
	p2pDelete(t, p.caller, "delStreamProxy", key)
	p2pDelete(t, p.caller, "delStreamPusherProxy", push["data"].(map[string]any)["key"].(string))
	p.members(t, 0)
	shellWaitFor(t, "双方输出注销", func() bool { return !streamOnline(p.host, "pushed") && !streamOnline(p.caller, "relay") })
}
