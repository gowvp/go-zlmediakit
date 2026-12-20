package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// p2pOptions 由官方 WebRTCUrl 解析，只有值为 1 才经过信令端口。
	p2pOptions = "signaling_protocols=1&peer_room_id=host"
	// p2pKeepAlive 跨过一次 Keeper 的 15 秒保活周期，验证在途呼叫不会被误清理。
	p2pKeepAlive = 16
)

type p2pPair struct {
	host, caller harness.Server
	raw, roomKey string
}

// TestRTCP2P 用两个独立的服务建立房间呼叫，避免把本地媒体源误当成代理输出。
func TestRTCP2P(t *testing.T) {
	harness.RequireFFmpeg(t)
	t.Run("WS", func(t *testing.T) { p2pMedia(t, false) })
	t.Run("WSS", func(t *testing.T) { p2pMedia(t, true) })
}

// p2pStart 只开启一种信令监听，WSS 必须经过测试证书完成 TLS 握手。
func p2pStart(t *testing.T, secure bool, h *harness.HookServer) p2pPair {
	overlays := []harness.ConfigOverlay{hlsOverlay("general", "wait_add_track_ms", "0"), hlsOverlay("general", "maxStreamWaitMS", "500"), hlsOverlay("protocol", "continue_push_ms", "0")}
	host := harness.StartServer(t, harness.StartOptions{EnableSignaling: true, SignalingTLS: secure, ExtraOverlays: overlays, Hook: h, HookNames: []string{"on_play", "on_publish"}})
	caller := harness.StartServer(t, harness.StartOptions{ExtraOverlays: overlays})
	return p2pRegister(t, host, caller, secure)
}

// p2pRegister 让不同 ICE 策略和信令测试共用同一个真实注册入口。
func p2pRegister(t *testing.T, host, caller harness.Server, secure bool) p2pPair {
	t.Helper()
	ip := "127.0.0.1"
	if host.Target() == harness.TargetOracle {
		ip = "host.docker.internal"
	}
	scheme, ssl := "webrtc", "0"
	if secure {
		scheme, ssl = "webrtcs", "1"
	}
	port := strconv.Itoa(host.Ports().Shell)
	key := "127.0.0.1:" + port
	reg := shellAPI(t, host, "addWebrtcRoomKeeper", "server_host", "127.0.0.1", "server_port", port, "room_id", "host", "ssl", ssl)
	if reg["code"] != float64(0) || reg["data"].(map[string]any)["room_key"] != key {
		t.Fatal(reg)
	}
	return p2pPair{host, caller, fmt.Sprintf("%s://%s:%s/live/", scheme, ip, port), key}
}

// pull 允许官方版缺少房间号时先等信令事务超时，避免 HTTP 客户端提前结束请求。
func (p p2pPair) pull(t *testing.T, options string) map[string]any {
	t.Helper()
	// 官方版查不到媒体时会主动关连接，重建代理的 POST 不能复用刚查过下线的连接。
	client := http.Client{Timeout: shellPollTimeout, Transport: &http.Transport{DisableKeepAlives: true}}
	q := url.Values{"secret": {p.caller.Secret()}, "vhost": {"__defaultVhost__"}, "app": {"live"}, "stream": {"relay"}, "url": {p.raw + "camerartsp?" + options}, "retry_count": {"0"}, "timeout_sec": {"15"}, "enable_hls": {"0"}}
	resp, err := client.PostForm(p.caller.HTTPBaseURL()+"/index/api/addStreamProxy", q)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() // 尽力清理：响应只使用一次
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// denied 在发布源之前验证鉴权顺序，拒绝之后同一个代理键必须可以重新使用。
func (p p2pPair) denied(t *testing.T, h *harness.HookServer) {
	h.SetHandler(hlsPlayHook, harness.HookHandler{Body: []byte(`{"code":-1,"msg":"forbidden"}`)})
	for _, tc := range []struct{ name, query, want string }{
		{"InvalidRoom", "signaling_protocols=1&peer_room_id=missing", `call refuses by server, reason: room_id: "missing" unregistered`},
		{"InvalidProtocol", "signaling_protocols=2&peer_room_id=host", "not support signaling_protocols: 2"},
		{"MissingRoom", "signaling_protocols=1", "recv response timeout"},
		{"Denied", p2pOptions, `call refuses by server, reason: [auth failed]: code:-1 msg:"forbidden"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := p.pull(t, tc.query)
			if got["code"] != float64(-1) || got["msg"] != tc.want {
				t.Fatal(got)
			}
			p.members(t, 0)
		})
	}
	h.SetHandler(hlsPlayHook, harness.HookHandler{Body: []byte(`{"code":0}`)})
}

// members 用动态 guest_id 关联两端和 Keeper 的传输，检查数量、归属和唯一性，遍历开销为 O(房间数)。
func (p p2pPair) members(t *testing.T, n int) map[string]string {
	t.Helper()
	var keepers, rooms []any
	shellWaitFor(t, "房间成员同步", func() bool {
		keepers, _ = shellAPI(t, p.host, "listWebrtcRoomKeepers")["data"].([]any)
		rooms, _ = shellAPI(t, p.host, "listWebrtcRooms")["data"].([]any)
		return len(keepers) == 1 && len(rooms) == n+1 && len(keepers[0].(map[string]any)["guests"].([]any)) == n
	})
	k := keepers[0].(map[string]any)
	if k["room_id"] != "host" || k["room_key"] != p.roomKey || len(k["tours"].([]any)) != 0 {
		t.Fatal(k)
	}
	guests := map[string]string{}
	transports := map[string]bool{}
	for _, entry := range k["guests"].([]any) {
		g := entry.(map[string]any)
		id, transport := g["guest_id"].(string), g["transport_identifier"].(string)
		if transport == "" || transports[transport] || guests[id] != "" {
			t.Fatal(k)
		}
		guests[id] = transport
		transports[transport] = true
	}
	p.checkRooms(t, rooms, guests)
	return guests
}

// checkRooms 主叫是独立的临时注册，退出后不能出现在常驻 Keeper 列表里。
func (p p2pPair) checkRooms(t *testing.T, rooms []any, guests map[string]string) {
	t.Helper()
	if got := shellAPI(t, p.caller, "listWebrtcRoomKeepers"); got["code"] != float64(0) || got["data"] != nil {
		t.Fatal(got)
	}
	seen := map[string]bool{}
	for _, entry := range rooms {
		room := entry.(map[string]any)
		id := room["room_id"].(string)
		tours, visitors := room["tours"].([]any), room["guests"].([]any)
		if id == "host" {
			if len(visitors) != len(guests) || len(tours) != 0 {
				t.Fatal(room)
			}
			for _, v := range visitors {
				guest := v.(map[string]any)["guest_id"].(string)
				if guests[guest] == "" || seen[guest] {
					t.Fatal(room)
				}
				seen[guest] = true
			}
			continue
		}
		if len(visitors) != 0 || len(tours) != 1 || !strings.HasPrefix(id, "ringing_") || len(id) != 24 {
			t.Fatal(room)
		}
		tour := tours[0].(map[string]any)
		key := tour["guest_id"].(string)
		if tour["room_id"] != "host" || !strings.HasPrefix(key, id+"_") || len(key) != 41 || guests[key] == "" {
			t.Fatal(room)
		}
	}
	if len(seen) != len(guests) {
		t.Fatal(rooms)
	}
}

// p2pMedia 保持两路相反方向的呼叫同时在线，按实际删除顺序核对剩余成员。
// 允许超长：步骤围绕同一对活跃会话，不同阶段复用真实的来宾和代理键。
func p2pMedia(t *testing.T, secure bool) {
	h := harness.StartHookServer(t)
	p := p2pStart(t, secure, h)
	if !secure {
		p.denied(t, h)
	}
	proxyCamera(t, p.host, "rtsp")
	proxyCamera(t, p.caller, "rtsp")
	add := p.pull(t, p2pOptions)
	if add["code"] != float64(0) {
		t.Fatal(add)
	}
	key := add["data"].(map[string]any)["key"].(string)
	info := shellAPI(t, p.caller, "getWebrtcProxyPlayerInfo", "key", key)["data"].(map[string]any)
	if info["signaling_protocol"] != "websocket" || info["role"] != "client" {
		t.Fatal(info)
	}
	first := p.members(t, 1)
	push := shellAPI(t, p.caller, "addStreamPusherProxy", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", "camerartsp", "dst_url", p.raw+"pushed?"+p2pOptions, "retry_count", "0", "timeout_sec", "5")
	if push["code"] != float64(0) {
		t.Fatal(push)
	}
	both := p.members(t, 2)
	duration := 1
	if secure {
		duration = p2pKeepAlive
	}
	p2pDecode(t, p.caller, "relay", duration)
	p2pDecode(t, p.host, "pushed", 1)
	p2pDelete(t, p.caller, "delStreamProxy", key)
	remaining := p.members(t, 1)
	for guest, transport := range remaining {
		if first[guest] != "" || both[guest] != transport {
			t.Fatal(first, both, remaining)
		}
	}
	p2pDelete(t, p.caller, "delStreamPusherProxy", push["data"].(map[string]any)["key"].(string))
	p.members(t, 0)
	shellWaitFor(t, "双方输出注销", func() bool { return !streamOnline(p.host, "pushed") && !streamOnline(p.caller, "relay") })
	if again := p.pull(t, p2pOptions); again["code"] != float64(0) {
		t.Fatal(again)
	}
	p.members(t, 1)
	if err := p.caller.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "断线移除来宾", func() bool {
		data := shellAPI(t, p.host, "listWebrtcRoomKeepers")["data"].([]any)
		return len(data) == 1 && len(data[0].(map[string]any)["guests"].([]any)) == 0
	})
	if del := shellAPI(t, p.host, "delWebrtcRoomKeeper", "room_key", p.roomKey); del["code"] != float64(0) {
		t.Fatal(del)
	}
	for _, name := range []string{"listWebrtcRoomKeepers", "listWebrtcRooms"} {
		shellWaitFor(t, "注销后清空"+name, func() bool { got := shellAPI(t, p.host, name); return got["code"] == float64(0) && got["data"] == nil })
	}
}

// p2pDelete 验证本次删除确实命中了活动代理，避免把空操作当成正常关闭。
func p2pDelete(t *testing.T, s harness.Server, method, key string) {
	t.Helper()
	got := shellAPI(t, s, method, "key", key)
	if got["code"] != float64(0) || got["data"].(map[string]any)["flag"] != true {
		t.Fatal(got)
	}
}

// p2pDecode 只统计目标流中实际解码的 320×240 视频帧，用关键帧和总帧数排除空媒体或中断。
func p2pDecode(t *testing.T, s harness.Server, name string, seconds int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Duration(seconds)*time.Second+shellAPITimeout)
	defer cancel()
	raw := "rtmp://" + harness.ServerAddr(s, s.Ports().RTMP) + "/live/" + name
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-analyzeduration", "500000", "-read_intervals", "%+"+strconv.Itoa(seconds), "-select_streams", "v", "-show_entries", "frame=pict_type,width,height", "-of", "csv=p=0", raw)
	out, err := cmd.CombinedOutput()
	frames := strings.Count(string(out), "320,240,")
	if err != nil || frames < seconds*10 || !strings.Contains(string(out), "320,240,I") {
		t.Fatalf("%s 解码失败 %v %s", name, err, out)
	}
	t.Logf("%s H264 320×240，采样 %d 秒，解码 %d 帧", name, seconds, frames)
}
