package conformance

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// 登记房间后，主叫的代理键由应用名和流名确定，建立期间也用同一把键查询。
const pendingRelayKey = "__defaultVhost__/live/relay"

// TestProxyPendingRelay 在相同的仅中继策略下对照提前查询与不查询，二者都必须能收发媒体。
func TestProxyPendingRelay(t *testing.T) {
	harness.RequireFFmpeg(t)
	t.Run("Control", func(t *testing.T) { pendingRelay(t, false) })
	t.Run("Query", func(t *testing.T) { pendingRelay(t, true) })
}

// pendingRelay 让代理先等待房间服务器给出 TURN 配置，再验证查询没有改变后续使用的候选。
func pendingRelay(t *testing.T, query bool) {
	t.Helper()
	overlays := []harness.ConfigOverlay{
		hlsOverlay("general", "wait_add_track_ms", "0"), hlsOverlay("protocol", "continue_push_ms", "0"),
		hlsOverlay("rtc", "iceTransportPolicy", "1"), hlsOverlay("rtc", "iceUfrag", rand.Text()), hlsOverlay("rtc", "icePwd", rand.Text()),
	}
	host := harness.StartServer(t, harness.StartOptions{EnableSignaling: true, EnableTURN: true, ExtraOverlays: overlays})
	caller := harness.StartServer(t, harness.StartOptions{ExtraOverlays: overlays})
	p := p2pRegister(t, host, caller, false)
	proxyCamera(t, host, "rtsp")
	id := pullBehindGate(t, p, query)
	// 官方允许只有一端提供中继。Go 主叫拿到 TURN 后还要求只收集并选中本地中继。
	if local, remote := p.checkPolicy(t, pendingRelayKey, "1"); caller.Target() == harness.TargetGo && !local {
		t.Fatalf("仅中继且已下发 TURN 时没有选中本地中继，对端中继 %t", remote)
	}
	info := shellAPI(t, caller, iceProxyAPI, "key", pendingRelayKey)["data"].(map[string]any)
	if info["signaling_protocol"] != "websocket" || query && info["transport_id"] != id {
		t.Fatal("注册前后传输标识或信令不符")
	}
	items := info["ice_checklists"].(map[string]any)["local_candidates"].([]any)
	if len(items) == 0 {
		t.Fatal("未返回本地候选")
	}
	for _, item := range items {
		if typ := item.(map[string]any)["type"]; caller.Target() == harness.TargetGo && typ != "relay" {
			t.Fatalf("仅中继时返回了本地 %v 候选", typ)
		}
	}
	p.verifyRelayMedia(t, pendingRelayKey)
}

// 允许超长：握手拦截、异步拉流和释放使用同一组通道，失败时也要放行转发器。
// pullBehindGate 用反向代理暂缓 WS 握手，确认提前查询发生在取得房间策略之前。
func pullBehindGate(t *testing.T, p p2pPair, query bool) string {
	t.Helper()
	forward := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: harness.ServerAddr(p.host, p.host.Ports().Shell)})
	ready, release := make(chan struct{}), make(chan struct{})
	notify := sync.OnceFunc(func() { close(ready) })
	resume := sync.OnceFunc(func() { close(release) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		notify()
		<-release
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	defer resume()
	addr := strings.TrimPrefix(server.URL, "http://")
	if p.caller.Target() == harness.TargetOracle {
		addr = strings.Replace(addr, "127.0.0.1", "host.docker.internal", 1)
	}
	p.raw = "webrtc://" + addr + "/live/"
	result := make(chan error, 1)
	go func() {
		q := url.Values{"secret": {p.caller.Secret()}, "vhost": {"__defaultVhost__"}, "app": {"live"}, "stream": {"relay"}, "url": {p.raw + "camerartsp?" + p2pOptions}, "retry_count": {"0"}, "timeout_sec": {"15"}, "enable_hls": {"0"}}
		out, err := proxyInfoRequest(p.caller, "addStreamProxy", q)
		if err == nil && out["code"] != json.Number("0") {
			err = fmt.Errorf("拉流失败，code=%v", out["code"])
		}
		result <- err
	}()
	select {
	case <-ready:
	case <-time.After(shellAPITimeout):
		t.Fatal("注册请求没有到达")
	}
	var id string
	if query {
		id = pendingRelayInfo(t, p.caller)
	}
	resume()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	return id
}

// pendingRelayInfo 在没有 offer 时连续读两次，确保调用本身不会建立 ICE 或分配另一个传输标识。
func pendingRelayInfo(t *testing.T, srv harness.Server) string {
	t.Helper()
	var id string
	for range 2 {
		out := shellAPI(t, srv, iceProxyAPI, "key", pendingRelayKey)
		data, ok := out["data"].(map[string]any)
		if !ok || out["code"] != float64(0) || data["signaling_protocol"] != "websocket" || data["has_offer_sdp"] != false || data["has_answer_sdp"] != false || data["srtp_send_ready"] != false || data["srtp_recv_ready"] != false {
			t.Fatalf("等待注册时状态不符，code=%v、offer=%v、answer=%v", out["code"], data["has_offer_sdp"], data["has_answer_sdp"])
		}
		current, ok := data["transport_id"].(string)
		if !ok || current == "" || id != "" && id != current {
			t.Fatal("等待注册时传输标识不稳定")
		}
		id = current
		ice := data["ice_checklists"].(map[string]any)
		if ice["ice_state"] != "Running" || ice["selected_pair"] != nil {
			t.Fatal("未注册就选中了候选")
		}
		for _, k := range []string{"local_candidates", "remote_candidates", "checklists"} {
			if list, ok := ice[k].([]any); !ok || len(list) != 0 || ice[k+"_count"] != float64(0) {
				t.Fatalf("注册前 %s 非空", k)
			}
		}
	}
	return id
}
