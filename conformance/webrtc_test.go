package conformance

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// rtcPath 是客户端提交原始 SDP 的入口。
	rtcPath = "/index/api/webrtc?"
	// rtcPlay 指向本组用例独立创建的 RTP 源。
	rtcPlay = rtcPath + "type=play&app=rtp&stream=rtc18"
	// rtcInvalid 是非空但无法协商的请求体，用来区分参数、查流和解析的顺序。
	rtcInvalid = "hello world"
)

// rtcCase 让每个用例独占服务与 UDP 端口，避免会话和 Hook 互相影响。
func rtcCase(t *testing.T, hook *harness.HookServer, extra ...harness.ConfigOverlay) *harness.Case {
	t.Helper()
	opt := harness.StartOptions{Hook: hook, ExtraOverlays: extra}
	if hook != nil {
		opt.HookNames = []string{"on_play"}
	}
	return harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "启动 WebRTC 播放与独立 RTP 源", Start: opt})
}

// TestWebRTCParams 逐项验证 type 和流参数，包括官方版只在调试时启用的 echo。
func TestWebRTCParams(t *testing.T) {
	c := rtcCase(t, nil)
	for _, q := range []string{"", "type=", "type=play", "type=play&app=rtp", "type=play&stream=rtc18", "type=play&app=&stream=", "type=echo", "type=foo", "type=PLAY", "type=-1", "type=0", "type=65536", "type=" + url.QueryEscape("中文&?"), "type=" + strings.Repeat("x", 1024)} {
		ipPost(c, rtcPath+q, "text/plain", rtcInvalid)
	}
	for _, q := range []string{"", "type=echo", "type=play"} {
		c.HTTP(ipRequest("POST", rtcPath+q, nil, hdr("Content-Length", "0")), ipRules()...)
	}
}

// TestWebRTCIPExempt 用同一客户端证明 version 被拦时播放入口仍然可以不带或带错 secret。
func TestWebRTCIPExempt(t *testing.T) {
	c := rtcCase(t, nil, ipOverlays(ipOutRange, false)...)
	ipGet(c, ipVersionSecret)
	for _, secret := range []string{"", "&secret=wrong"} {
		ipPost(c, rtcPath+"type=play"+secret, "application/sdp", rtcInvalid)
	}
}

// TestWebRTCMissing 先查流再解析 SDP，缺流时必须等查流超时才返回。
func TestWebRTCMissing(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("general", "maxStreamWaitMS", "500"))
	start := time.Now()
	ipPost(c, rtcPlay, "application/sdp", rtcInvalid)
	if time.Since(start) < 400*time.Millisecond {
		t.Fatal("没有等待媒体源上线")
	}
}

// TestWebRTCHook 在不存在的流上核对鉴权先于查流、拒绝与超时的完整错误文字。
func TestWebRTCHook(t *testing.T) {
	h := harness.StartHookServer(t)
	c := rtcCase(t, h, hlsOverlay("general", "maxStreamWaitMS", "300"), hlsOverlay("hook", "timeoutSec", "1"), hlsOverlay("hook", "retry", "0"))
	for i, v := range []hlsPlayCase{{"allow", `{"code":0}`, 0}, {"deny", `{"code":-1,"msg":"forbidden"}`, 0}, {"bad", "not json", 0}, {"timeout", `{"code":0}`, 3 * time.Second}} {
		h.SetHandler(hlsPlayHook, harness.HookHandler{Headers: []harness.Header{hdr("Content-Type", "application/json")}, Body: []byte(v.body), Delay: v.delay})
		ipPost(c, rtcPlay+"&token="+v.name, "text/plain", rtcInvalid)
		rules := rtcHookRules()
		c.HookWait(hlsPlayHook, i+1, hlsHookWait, rules...)
	}
}

// TestWebRTCLate 收到查流事件再推流，验证挂起请求确实会在同名媒体源上线时继续协商。
func TestWebRTCLate(t *testing.T) {
	h := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "等待媒体源后推流", Start: harness.StartOptions{
		Hook: h, HookNames: []string{"on_play", "on_stream_not_found"},
		ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("general", "wait_add_track_ms", "0"), hlsOverlay("rtc", "externIP", "127.0.0.1")},
	}})
	_, offer := rtcPeer(t, "video/H264", "")
	done := make(chan error, 1)
	var ans map[string]any
	go func() {
		var err error
		ans, err = rtcOffer(c.Server(), offer)
		done <- err
	}()
	rules := rtcHookRules()
	c.HookWait(hlsPlayHook, 1, hlsHookWait, rules...)
	c.HookWait(hlsNotFoundHook, 1, hlsHookWait, rules...)
	rtcPublisher(t, c)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if ans["id"] == nil {
		t.Fatal("上线后仍然查不到流", ans)
	}
	rtcAnswerDoc(t, c, ans, false)
}

// rtcHookRules 保留原始参数，只替换每次连接新生成的会话号。
func rtcHookRules() []harness.Rule {
	return append(hlsHookRules(), harness.Rule{In: harness.InBody, Regex: `&session=([0-9]+-[0-9]+)`, Shape: `[0-9]+-[0-9]+`, Tag: "session", Reason: "URL 追加的会话号由线程号和 fd 组成"})
}
