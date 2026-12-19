package conformance

import (
	"bytes"
	"encoding/json"
	"maps"
	"math"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

const (
	// owlPrefix 使用测试台的隔离接收器，避免请求发到实际业务地址。
	owlPrefix = "/index/hook/"
	// owlQuery 只用固定测试串核对回调地址的查询参数是否原样保留。
	owlQuery = "?owl_secret=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	// owlLive 让推流、播放、录制和无人观看都指向同一条真实流。
	owlLive = "owl11"
)

// owlHookCase 按客户端 POST 写入八个地址，另设业务接收端注册但 Setup 没有配置的 RTP 超时地址。
func owlHookCase(t *testing.T, h *harness.HookServer) *harness.Case {
	t.Helper()
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "配置并重启隔离进程，发布和录制测试流", Start: harness.StartOptions{
		Hook: h, HookNames: []string{"on_rtp_server_timeout"},
		ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtp_proxy", "timeoutSec", rtpTimeoutSec), hlsOverlay("hook", "stream_changed_schemas", "rtsp"), hlsOverlay("rtc", "port", "0"), hlsOverlay("rtc", "tcpPort", "0")},
	}})
	p := c.Server().Ports()
	c.SetVar("rtc.port", strconv.Itoa(p.RTCUDP))
	c.SetVar("rtc.tcpPort", strconv.Itoa(p.RTCUDP))
	c.SetVar("rtp_proxy.port_range", strconv.Itoa(p.RTCUDP+1)+"-"+strconv.Itoa(p.RTCPortRangeEnd))
	req := owlSetupRequest(t)
	// 一共八个配置项，保留业务端在地址中传递的查询参数。
	for _, name := range owlHooks() {
		val := "{{hook.base}}/" + name
		req.Body = bytes.ReplaceAll(req.Body, []byte(val), []byte(val+owlQuery))
	}
	owlCheck(t, c, req)
	owlCheck(t, c, owlPost(t, "setServerConfig", map[string]any{"hook.on_rtp_server_timeout": "{{hook.base}}/on_rtp_server_timeout" + owlQuery}))
	owlCheck(t, c, owlPost(t, "restartServer", nil))
	owlWaitConfig(t, c.Server(), false)
	c.RelaunchAfterExit(t)
	owlWaitConfig(t, c.Server(), true)
	return c
}

// owlReceiver 把每次回调和同一个测试进程关联，方便核对实际端口和录像。
type owlReceiver struct {
	*harness.HookServer
	c *harness.Case
}

// event 等待指定次序的回调，确保真正的服务端命中了带查询参数的 POST 地址。
func (h owlReceiver) event(t *testing.T, name string, n int) map[string]any {
	t.Helper()
	wait := rtmpRetryWait
	if name == "on_server_keepalive" || name == "on_stream_none_reader" {
		wait = muxerHookWait
	}
	calls, err := h.WaitFor(owlPrefix+name, n, wait)
	if err != nil {
		t.Fatal(err)
	}
	call := calls[n-1]
	var obj map[string]any
	if err := json.Unmarshal(call.Body, &obj); err != nil {
		t.Fatal(err)
	}
	if call.Method != "POST" || call.Target != owlPrefix+name+owlQuery || obj["mediaServerId"] != "owl-12" {
		t.Fatalf("%s 请求合同不符", name)
	}
	owlNumber(t, obj, "hook_index")
	// 保活和收流的相对顺序取决于启动耗时，序号只核对非负整数。
	delete(obj, "hook_index")
	h.c.Doc(name+"_"+strconv.Itoa(n), func(srv harness.Server) (any, error) {
		return owlBody(t, srv, name, obj), nil
	})
	return obj
}

// owlSession 预先完成握手和建流，让鉴权拒绝和先播后推使用相同的客户端。
func owlSession(t *testing.T, srv harness.Server) *w.Session {
	t.Helper()
	s, err := w.Dial(harness.ServerAddr(srv, srv.Ports().RTMP))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.Setup()
	s.SendCmd(0, w.CreateStreamCmd(2))
	s.Drain("create")
	return s
}

// owlReject 用 RTMP 线上的错误状态和连接关闭验证拒绝已经生效。
func owlReject(t *testing.T, srv harness.Server, publish bool) {
	t.Helper()
	s := owlSession(t, srv)
	want := "NetStream.Play.BadAuth"
	if publish {
		s.SendCmd(w.MediaStream, w.PublishCmd(3, "blocked?token=x", "live"))
		want = "NetStream.Publish.BadAuth"
	} else {
		s.SendCmd(w.MediaStream, w.PlayCmd(4, owlLive+"?token=x"))
	}
	s.Drain("reject", w.UntilClosed(), w.MaxWait(rtmpReportWait))
	if !s.Saw(want) || !s.Closed() || s.Err() != nil {
		t.Fatalf("未按预期拒绝 %s，关闭 %v，错误 %v", want, s.Closed(), s.Err())
	}
}

// owlRunMedia 用真实双轨推流、解码和录像检查鉴权成功对数据面的影响。
func owlRunMedia(t *testing.T, c *harness.Case, h owlReceiver) {
	t.Helper()
	srv := c.Server()
	h.SetHandler(owlPrefix+"on_publish", harness.HookHandler{StatusCode: 200, Body: []byte(`{"code":1,"msg":"预览推流鉴权失败"}`)})
	owlReject(t, srv, true)
	h.event(t, "on_publish", 1)
	h.SetHandler(owlPrefix+"on_publish", harness.HookHandler{StatusCode: 200, Body: []byte(`{"code":0,"enable_audio":true,"enable_rtsp":true,"enable_hls_fmp4":false,"auto_close":false}`)})
	owlWake(t, srv, h)
	h.SetHandler(owlPrefix+"on_play", harness.HookHandler{StatusCode: 200, Body: []byte(`{"code":1,"msg":"预览播放鉴权失败"}`)})
	owlReject(t, srv, false)
	h.event(t, "on_play", 2)
	h.SetHandler(owlPrefix+"on_play", harness.HookHandler{StatusCode: 200, Body: []byte(`{"code":0,"msg":"success"}`)})
	h.SetHandler(owlPrefix+"on_stream_none_reader", harness.HookHandler{StatusCode: 200, Body: []byte(`{"code":0,"close":true}`)})
	args := map[string]any{"vhost": "__defaultVhost__", "app": "live", "stream": owlLive, "type": 1}
	owlCheck(t, c, owlPost(t, "startRecord", args))
	proxyDecode(t, srv, owlLive)
	h.event(t, "on_play", 3)
	owlCheck(t, c, owlPost(t, "stopRecord", args))
}

// owlWake 先播放不存在的流，再用同名真实发布唤醒等待中的播放端。
func owlWake(t *testing.T, srv harness.Server, h owlReceiver) {
	t.Helper()
	player := owlSession(t, srv)
	player.SendCmd(w.MediaStream, w.PlayCmd(4, owlLive+"?token=wait"))
	h.event(t, "on_stream_not_found", 1)
	p, err := harness.PushRTMP(t.Context(), "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/"+owlLive, harness.StreamSpec{Video: "h264", Audio: "aac", Width: 320, Height: 240, FPS: 15, SampleRate: 44100})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Stop(); err != nil {
			t.Logf("服务关流后结束推送 %v", err)
		}
	})
	waitTracksReady(t, srv, owlLive)
	player.Drain("play", w.MaxWait(time.Second), w.StopAfter(w.IsStatus("NetStream.Play.Start")))
	if !player.Saw("NetStream.Play.Start") || player.Err() != nil {
		t.Fatalf("推流后未唤醒播放 %v", player.Err())
	}
	player.Close()
	h.event(t, "on_play", 1)
	h.event(t, "on_publish", 2)
	h.event(t, "on_stream_changed", 1)
}

// TestOwl_9WebHooks 只通过隔离进程的公开接口和 RTMP 触发回调。
func TestOwl_9WebHooks(t *testing.T) {
	harness.RequireFFmpeg(t)
	receiver := harness.StartHookServer(t)
	c := owlHookCase(t, receiver)
	h := owlReceiver{receiver, c}
	start := time.Now()
	h.event(t, "on_server_started", 1)
	t.Log("启动配置已核实")
	owlRunMedia(t, c, h)
	idle := time.Now()
	resp := rtpHTTP(c, owlPost(t, "openRtpServer", map[string]any{"port": 0, "stream_id": "idle11", "ssrc": 77, "tcp_mode": 1, "re_use_port": true}), rtpPortRules()...)
	port, ok := resp.JSONString("port")
	timeout := h.event(t, "on_rtp_server_timeout", 1)
	if !ok || port != strconv.Itoa(owlNumber(t, timeout, "local_port")) || time.Since(idle) < 2*time.Second {
		t.Fatal("RTP 超时与实际端口或期限不符")
	}
	rtpWaitListEmpty(t, c)
	h.event(t, "on_server_keepalive", 1)
	first := time.Now()
	h.event(t, "on_server_keepalive", 2)
	delta := time.Since(first)
	if delta < 8*time.Second || delta > 12*time.Second {
		t.Fatalf("保活间隔 %v", delta)
	}
	t.Log("保活间隔", delta)
	h.event(t, "on_record_mp4", 1)
	h.event(t, "on_stream_none_reader", 1)
	t.Log("启动至无人", time.Since(start), "停播至无人", time.Since(idle))
	if delay := time.Since(idle); delay < 28*time.Second || delay > 36*time.Second {
		t.Fatalf("停止播放并完成录制后无人回调耗时 %v", delay)
	}
	h.event(t, "on_stream_changed", 2)
	online := owlCheck(t, c, owlPost(t, "getMediaList", map[string]any{"app": "live", "stream": owlLive}))
	if _, ok := online.JSONString("data[0].stream"); ok {
		t.Fatalf("无人应答要求关闭后流仍在线 %s", online.Body)
	}
}

// owlNumber 先区分缺失、空值和数字，再按客户端的非负整数类型检查，避免零值误过。
func owlNumber(t *testing.T, m map[string]any, k string) int {
	t.Helper()
	f, ok := m[k].(float64)
	if !ok || f < 0 || math.Trunc(f) != f {
		t.Fatalf("%s 不是非负整数 %v", k, m[k])
	}
	return int(f)
}

// owlEndpoint 先校验地址、端口和连接编号，容器网关与本机地址、临时端口、会话编号每次都不同。
func owlEndpoint(t *testing.T, m map[string]any, ip, port, id string) {
	t.Helper()
	addr, _ := m[ip].(string)
	num := owlNumber(t, m, port)
	if net.ParseIP(addr) == nil || num < 1 || num > 65535 {
		t.Fatalf("无效连接 %v", m)
	}
	if id != "" {
		v, ok := m[id].(string)
		if !ok || v == "" {
			t.Fatalf("缺少连接标识 %v", m)
		}
		m[id] = "session"
	}
	m[ip], m[port] = "address", "port"
}

// owlBody 按接收端参数结构核对动态字段，其余键名、类型和取值直接和官方金样对照。
func owlBody(t *testing.T, srv harness.Server, name string, m map[string]any) any {
	t.Helper()
	switch name {
	case "on_server_started":
		// 业务端用空结构接收启动通知。只提取影响时序和身份的配置，避免保存完整配置中的密钥。
		got := map[string]any{}
		for key, want := range map[string]string{"general.mediaServerId": "owl-12", "hook.enable": "1", "hook.alive_interval": "10", "hook.timeoutSec": "10", "general.streamNoneReaderDelayMS": "30000"} {
			if m[key] != want {
				t.Fatalf("启动时 %s 实际 %v", key, m[key])
			}
			got[key] = m[key]
		}
		return got
	case "on_server_keepalive":
		data, ok := m["data"].(map[string]any)
		if !ok || len(data) != 16 {
			t.Fatalf("保活统计不完整 %v", data)
		}
		// 统计数量随采样时刻和实现变化，保留全部计数器名称并检查整数类型。
		for k := range data {
			owlNumber(t, data, k)
			data[k] = "counter"
		}
	case "on_publish", "on_play", "on_stream_not_found":
		owlEndpoint(t, m, "ip", "port", "id")
	case "on_stream_changed":
		if m["regist"] == true {
			owlRegistration(t, srv, m)
		}
	case "on_record_mp4":
		owlFile(t, srv, m)
	case "on_rtp_server_timeout":
		// 端口由 openRtpServer 动态分配，调用方会核对这次分配的实际端口。
		result := maps.Clone(m)
		result["local_port"] = "allocated"
		return result
	}
	return m
}

// owlRegistration 校验 RTSP 输出仍指向原始 RTMP 连接；统计量按回调时已收到的帧变化。
func owlRegistration(t *testing.T, srv harness.Server, m map[string]any) {
	t.Helper()
	sock, ok := m["originSock"].(map[string]any)
	if !ok || owlNumber(t, sock, "local_port") != srv.Ports().RTMP {
		t.Fatalf("来源连接不符 %v", sock)
	}
	owlEndpoint(t, sock, "peer_ip", "peer_port", "identifier")
	owlEndpoint(t, sock, "local_ip", "local_port", "")
	for _, k := range []string{"createStamp", "aliveSecond", "bytesSpeed", "totalBytes", "readerCount", "totalReaderCount"} {
		owlNumber(t, m, k)
		m[k] = "sample"
	}
	tracks, ok := m["tracks"].([]any)
	if !ok || len(tracks) != 2 {
		t.Fatalf("缺少音视频轨道 %v", tracks)
	}
	for _, item := range tracks {
		track, ok := item.(map[string]any)
		if !ok || track["ready"] != true {
			t.Fatalf("轨道未就绪 %v", item)
		}
		// 接收端 Tracks 不读取 loss，官方只在所属轮询线程里附带它。
		delete(track, "loss")
		for _, k := range []string{"duration", "frames", "gop_interval_ms", "gop_size", "key_frames"} {
			if _, ok := track[k]; ok {
				owlNumber(t, track, k)
				track[k] = "sample"
			}
		}
	}
}

// owlFile 校验日期、文件名、大小、时长和真实双轨成片；路径根目录和录制时间由运行环境决定。
func owlFile(t *testing.T, srv harness.Server, m map[string]any) {
	t.Helper()
	path, _ := m["file_path"].(string)
	folder, _ := m["folder"].(string)
	rel := recordFileRE.FindString(path)
	size := owlNumber(t, m, "file_size")
	duration, _ := m["time_len"].(float64)
	const dir = "/live/" + owlLive + "/"
	if rel == "" || path != folder+rel || !strings.HasSuffix(folder, "/mp4_root"+dir) || m["file_name"] != filepath.Base(rel) || m["url"] != dir+rel || size == 0 || duration <= 0 || owlNumber(t, m, "start_time") == 0 {
		t.Fatalf("录像回调不符 %v", m)
	}
	checkRecordDecode(t, srv, recordRootDir+dir+rel, int64(size))
	for _, k := range []string{"file_name", "file_path", "folder", "file_size", "start_time", "time_len", "url"} {
		m[k] = "checked"
	}
}
