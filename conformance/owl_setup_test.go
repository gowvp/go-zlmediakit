package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestOwl_12APIs 保留原有单接口金样，空流、错误 URL 和空 SDP 只验证失败响应。
// 允许超长：把同一组单接口回归放在一起，便于按接口名独立复验。
func TestOwl_12APIs(t *testing.T) {
	optRules := optionalRules(apiCommonRules())

	t.Run("getServerConfig", func(t *testing.T) {
		c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true})
		rules := append(optRules, serverConfigRules()...)
		rules = append(rules, hookConfigRules(t)...)
		rules = append(rules, ignoredNumberBodyLengthRule("hook.on_server_started 差异"))
		c.HTTP(apiReq("getServerConfig"), rules...)
	})

	t.Run("setServerConfig", func(t *testing.T) {
		c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "setServerConfig"})
		c.HTTP(harness.API("setServerConfig", "protocol.add_mute_audio", "1"), optRules...)
	})

	t.Run("restartServer", func(t *testing.T) {
		c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "restartServer"})
		c.HTTP(harness.API("restartServer"), optRules...)
	})

	t.Run("getMediaList", func(t *testing.T) {
		c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true})
		c.HTTP(harness.API("getMediaList"), optRules...)
	})

	t.Run("close_streams", func(t *testing.T) {
		c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "close_streams"})
		c.HTTP(harness.API("close_streams", "schema", "rtmp", "stream", "nonexistent"), optRules...)
	})

	t.Run("openRtpServer", func(t *testing.T) {
		c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "openRtpServer"})
		rules := append(optRules, harness.Rule{
			In:     harness.InBody,
			Path:   "port",
			Shape:  `[0-9]+`,
			Tag:    "port",
			Reason: "动态分配的 RTP 端口号",
		})
		c.HTTP(harness.API("openRtpServer", "port", "0", "stream_id", "test_stream"), rules...)
	})

	t.Run("closeRtpServer", func(t *testing.T) {
		c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "closeRtpServer"})
		c.HTTP(harness.API("closeRtpServer", "stream_id", "test_stream"), optRules...)
	})

	t.Run("addStreamProxy", func(t *testing.T) {
		c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "addStreamProxy"})
		c.HTTP(harness.API("addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", "proxy", "url", "rtmp://127.0.0.1/none"), optRules...)
	})

	t.Run("startRecord", func(t *testing.T) {
		c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "startRecord"})
		c.HTTP(harness.API("startRecord", "type", "0", "vhost", "__defaultVhost__", "app", "live", "stream", "test"), optRules...)
	})

	t.Run("stopRecord", func(t *testing.T) {
		c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "stopRecord"})
		c.HTTP(harness.API("stopRecord", "type", "0", "vhost", "__defaultVhost__", "app", "live", "stream", "test"), optRules...)
	})

	t.Run("webrtc", func(t *testing.T) {
		c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "webrtc"})
		c.HTTP(harness.API("webrtc", "type", "play", "app", "live", "stream", "test"), optRules...)
	})
}

// owlPost 按 pkg/zlm/zlm.go 把密钥和业务字段一起放进 JSON，保留数字、布尔和空字符串的原类型。
func owlPost(t *testing.T, name string, args map[string]any) harness.Request {
	t.Helper()
	body := map[string]any{"secret": "{{secret}}"}
	maps.Copy(body, args)
	if body["secret"] == nil {
		delete(body, "secret")
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return snapFormRequest("/index/api/"+name, "application/json", string(data))
}

// owlSetupRequest 按只读快照 driver_zlm.go 的 Setup 和 pkg/zlm/config.go 的 JSON 标签构造启用 RTC 时的 38 键。
func owlSetupRequest(t *testing.T) harness.Request {
	t.Helper()
	args := map[string]any{
		"rtc.externIP": "127.0.0.1", "general.mediaServerId": "owl-12",
		"hook.enable": "1", "hook.on_flow_report": "", "hook.on_record_ts": "", "hook.on_rtsp_auth": "",
		"hook.on_rtsp_realm": "", "hook.on_shell_login": "", "hook.timeoutSec": "10", "hook.alive_interval": "10",
		"protocol.enable_ts": "0", "protocol.enable_fmp4": "0", "protocol.enable_hls": "0", "protocol.enable_hls_fmp4": "1",
		"rtmp.enhanced": "1", "general.streamNoneReaderDelayMS": "30000", "protocol.continue_push_ms": "3000",
		"rtp_proxy.port_range": "{{rtp_proxy.port_range}}", "ffmpeg.log": "./fflogs/ffmpeg.log",
		"protocol.add_mute_audio": "0", "rtp.lowLatency": "1", "rtsp.lowLatency": "1",
		"general.unready_frame_cache": "50", "general.mergeWriteMS": "100", "general.listen_ip": "0.0.0.0",
		"record.appName": "", "record.fastStart": "1", "record.enableFmp4": "0",
		"rtc.port": "{{rtc.port}}", "rtc.tcpPort": "{{rtc.tcpPort}}",
	}
	for _, name := range owlHooks() {
		args["hook."+name] = "{{hook.base}}/" + name
	}
	if len(args) != 38 {
		t.Fatalf("Setup 期望 38 键，实际 %d", len(args))
	}
	return owlPost(t, "setServerConfig", args)
}

// owlHooks 集中列出客户端启用的八个回调，保证请求、文件和回读核对的是同一批地址。
func owlHooks() []string {
	return []string{"on_play", "on_publish", "on_stream_none_reader", "on_stream_not_found",
		"on_record_mp4", "on_stream_changed", "on_server_keepalive", "on_server_started"}
}

// owlConfigRules 让动态字段既能逐项验证配置值，又能在 HTTP 和磁盘金样里保持稳定。
func owlConfigRules(file bool) []harness.Rule {
	rules := serverConfigRules()
	for _, name := range owlHooks() {
		rules = append(rules, harness.Rule{In: harness.InBody, Path: `data[0]["hook.` + name + `"]`,
			Equals: "{{hook.base}}/" + name, Reason: "本用例的 Hook 接收地址由测试台分配"})
	}
	if !file {
		return append(append(rules, apiCommonRules()...), ignoredNumberBodyLengthRule("回调地址长度"))
	}
	for i, r := range rules {
		field := strings.TrimSuffix(strings.TrimPrefix(r.Path, `data[0]["`), `"]`)
		section, key, ok := strings.Cut(field, ".")
		if !ok {
			panic("配置项缺少章节：" + field)
		}
		rules[i].Path = ""
		rules[i].Regex = `(?ms)^\[` + regexp.QuoteMeta(section) + `\]\r?\n.*?^` + regexp.QuoteMeta(key) + `=([^\r\n]*)`
	}
	return rules
}

// owlWaitConfig 按客户端的半秒间隔轮询，确认前台进程退出后才由测试台拉起，恢复时还要核实 RTC 端口。
func owlWaitConfig(t *testing.T, srv harness.Server, online bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := &http.Client{Timeout: time.Second}
	body := owlPost(t, "getServerConfig", map[string]any{"secret": srv.Secret()}).Body
	for {
		select {
		case <-ctx.Done():
			t.Fatalf("等待 getServerConfig online=%v 超时", online)
		case <-time.After(500 * time.Millisecond):
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.HTTPBaseURL()+"/index/api/getServerConfig", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			if !online && srv.Alive() != nil {
				t.Log("前台进程退出，getServerConfig 不可达")
				return
			}
			continue
		}
		var result struct {
			Code int
			Data []map[string]string
		}
		decodeErr := json.NewDecoder(resp.Body).Decode(&result)
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if online && resp.StatusCode == http.StatusOK && decodeErr == nil && result.Code == 0 && len(result.Data) > 0 &&
			result.Data[0]["rtc.port"] == strconv.Itoa(srv.Ports().RTCUDP) {
			return
		}
	}
}

// owlApplySetup 每次先读再写，只有读到的非空 RTC 端口发生变化才触发重启，回读与落盘都比对完整内容。
func owlApplySetup(t *testing.T, c *harness.Case, first bool) {
	t.Helper()
	rules := owlConfigRules(false)
	if first {
		rules = append(serverConfigRules(), hookConfigRules(t)...)
		rules = append(rules, apiCommonRules()...)
		rules = append(rules, ignoredNumberBodyLengthRule("启动回调地址长度"))
	}
	current := c.HTTP(owlPost(t, "getServerConfig", nil), rules...)
	old, ok := current.JSONString(`data[0]["rtc.port"]`)
	if !ok {
		t.Fatal("缺少原 RTC 端口")
	}
	p := c.Server().Ports()
	goal := strconv.Itoa(p.RTCUDP)
	c.SetVar("rtc.port", goal)
	c.SetVar("rtc.tcpPort", goal)
	c.SetVar("mediaServerId", "owl-12")
	c.SetVar("rtp_proxy.port_range", strconv.Itoa(p.RTCUDP+1)+"-"+strconv.Itoa(p.RTCPortRangeEnd))
	resp := owlCheck(t, c, owlSetupRequest(t))
	changed, ok := resp.JSONString("changed")
	restart := old != "" && old != goal
	if !ok || first != (changed != "0") || restart != first {
		t.Fatalf("配置变更不符，原端口 %q，目标 %q，changed=%q", old, goal, changed)
	}
	t.Logf("POST 38 键，rtc.port %s → %s，changed=%s，restart=%v", old, goal, changed, restart)
	c.File("/opt/media/conf/config.ini", harness.FileOptions{Content: true}, owlConfigRules(true)...)
	if restart {
		owlCheck(t, c, owlPost(t, "restartServer", nil))
		owlWaitConfig(t, c.Server(), false)
		c.RelaunchAfterExit(t)
		owlWaitConfig(t, c.Server(), true)
	}
	c.HTTP(owlPost(t, "getServerConfig", nil), owlConfigRules(false)...)
}

// TestOwl_SetupConfig 从禁用端口开始，按客户端顺序下发两次，复验变更重启、同端口不重启和真实视频播放。
func TestOwl_SetupConfig(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "配置并重新启动独立的前台进程",
		Start: harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
			hlsOverlay("rtc", "port", "0"), hlsOverlay("rtc", "tcpPort", "0"), hlsOverlay("general", "wait_add_track_ms", "0"),
		}}})
	c.SetVar("rtc.port", "0")
	c.SetVar("rtc.tcpPort", "0")
	owlApplySetup(t, c, true)
	owlApplySetup(t, c, false)
	// 端口段首留给 RTC，余下范围内选择测试台已映射的 UDP 端口，避免容器内外路由不同。
	port := c.Server().Ports().RTCPortRangeStart
	c.SetVar("owl.rtp", strconv.Itoa(port))
	open := owlPost(t, "openRtpServer", map[string]any{"port": "{{owl.rtp}}", "tcp_mode": 0, "stream_id": "rtc18", "ssrc": 0x1818})
	open.Body = bytes.ReplaceAll(open.Body, []byte(`"{{owl.rtp}}"`), []byte("{{owl.rtp}}"))
	c.HTTP(open, append(apiCommonRules(), harness.Rule{In: harness.InBody, Path: "port", Equals: "{{owl.rtp}}", Reason: "与请求的收流端口一致"})...)
	rtpSend(t, rtpUDPConn(t, port), rtpPackets(t, 0x1818), false)
	hlsWaitOnline(t, c, "rtsp", "rtc18", true)
	receiver := rtcConnect(t, c)
	media := rtcCapture(t, receiver)
	pair, err := receiver.pc.GetReceivers()[0].Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil || pair.Remote == nil || int(pair.Remote.Port) != c.Server().Ports().RTCUDP {
		t.Fatalf("ICE 没有选中新配置的 UDP 端口 %d，实际 %v，错误 %v", c.Server().Ports().RTCUDP, pair, err)
	}
	t.Logf("重启后实际 ICE 端口 %d", pair.Remote.Port)
	c.Doc("重启后通过新 RTC 端口播放 H264", func(harness.Server) (any, error) { return media, nil })
	if err := receiver.pc.Close(); err != nil {
		t.Fatal(err)
	}
}
