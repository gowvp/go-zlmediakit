package conformance

import (
	"encoding/json"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// flowPlayPath 与流量回调共用同一接收端，用来核对媒体标识和鉴权连接。
	flowPlayPath = "/index/hook/on_play"
	// flowKB 是测试配置的 1KB 字节下限。
	flowKB = 1024
)

// flowServer 独占本地媒体进程和回调端口，按实际接收的媒体验证计数，避免记录动态时间和端口金样。
func flowServer(t *testing.T) (harness.Server, *harness.HookServer) {
	t.Helper()
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target.External() {
		t.Skip("测试需要独立设置流量阈值和 Hook")
	}
	h := harness.StartHookServer(t)
	srv := harness.StartServer(t, harness.StartOptions{Hook: h, HookNames: []string{"on_flow_report", "on_play", "on_publish"}, ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("general", "flowThreshold", "1"), hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("rtc", "timeoutSec", "2"), hlsOverlay("protocol", "continue_push_ms", "0"),
	}})
	return srv, h
}

// flowEvent 保留数值和布尔类型，以免缺失的零值或字符串也被当作有效回调。
type flowEvent struct {
	Schema, Protocol, App, Stream, Vhost, Params, IP, ID string
	Port                                                 int
	TotalBytes                                           uint64
	Duration                                             *uint64
	Player                                               *bool
}

// flowReports 只允许每个连接发一次，端口和会话号随进程变化，字节数和时长随接入点变化。
func flowReports(t *testing.T, h *harness.HookServer, n int) []flowEvent {
	t.Helper()
	calls, err := h.WaitFor(rtmpReportPath, n, rtcDeadline)
	if err != nil {
		for _, call := range h.Records() {
			t.Logf("%s %s", call.Path(), call.Body)
		}
		t.Fatal(err)
	}
	if _, err := h.WaitFor(rtmpReportPath, n+1, rtmpQuiet); err == nil {
		t.Fatal("多余流量报告", h.Records())
	}
	seen := map[string]bool{}
	var out []flowEvent
	for _, call := range calls {
		var e flowEvent
		if err := json.Unmarshal(call.Body, &e); err != nil {
			t.Fatal(err)
		}
		t.Logf("流量 %s", call.Body)
		if e.App != "live" || e.Vhost != "__defaultVhost__" || e.ID == "" || seen[e.ID] || net.ParseIP(e.IP) == nil || e.Port <= 0 || e.Port > 65535 || e.TotalBytes < flowKB || e.Duration == nil || e.Player == nil {
			t.Fatalf("报告字段或次数异常 %s", call.Body)
		}
		seen[e.ID] = true
		out = append(out, e)
	}
	return out
}

// TestFlowLive 通过同一路推流同时观看三种封装，关闭客户端后按各自收到的完整媒体核对报告。
// 允许超长：六个并发读者和重连共享同一个媒体源和回调记录，按时间顺序核对是否重复报告。
func TestFlowLive(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv, h := flowServer(t)
	recordLivePush(t, srv, "flv41")
	samples := map[string]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	// 并行读者按传输和封装区分，采集完成后再验证回调，避免同时读写结果表。
	for ext, clip := range map[string]func(io.Reader) ([]byte, error){"flv": flvClip, "ts": tsClip, "mp4": mp4Clip} {
		for _, scheme := range []string{"http", "ws"} {
			wg.Go(func() {
				b, err := liveSample(t.Context(), srv, scheme, ext, clip)
				if err != nil {
					t.Errorf("%s/%s: %v", scheme, ext, err)
					return
				}
				tracks, err := flvProbe(t, b)
				if err != nil || len(tracks) != 2 {
					t.Errorf("%s/%s 样本异常 %v %v", scheme, ext, tracks, err)
					return
				}
				t.Log(scheme, ext, len(b), tracks)
				mu.Lock()
				samples[scheme+"/"+map[string]string{"flv": "rtmp", "mp4": "fmp4", "ts": "ts"}[ext]] = len(b)
				mu.Unlock()
			})
		}
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	checkLiveReports(t, h, samples)
	// 同一路流重新接入，调高阈值后，即使收到了可用媒体也不能报告。
	rtmpApply(t, srv, "general.flowThreshold", "1024")
	for _, scheme := range []string{"http", "ws"} {
		if _, err := liveSample(t.Context(), srv, scheme, "flv", flvClip); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.WaitFor(rtmpReportPath, 7, rtmpQuiet); err == nil {
		t.Fatal("重新连接未达阈值仍然上报")
	}
}

// checkLiveReports 核对每个上报与播放鉴权共用连接，重用媒体源不会串流。
func checkLiveReports(t *testing.T, h *harness.HookServer, samples map[string]int) {
	t.Helper()
	auth := map[string]flowEvent{}
	for _, call := range h.Records() {
		if call.Path() != flowPlayPath {
			continue
		}
		var event flowEvent
		if err := json.Unmarshal(call.Body, &event); err != nil {
			t.Fatal(err)
		}
		auth[event.ID] = event
	}
	for _, e := range flowReports(t, h, len(samples)) {
		a := auth[e.ID]
		if a.IP != e.IP || a.Port != e.Port || a.Params != e.Params || a.Schema != e.Schema || a.Protocol != e.Protocol {
			t.Fatal("鉴权和流量连接不一致", a, e)
		}
		key := e.Protocol + "/" + e.Schema
		if !*e.Player || e.Stream != "flv41" || samples[key] == 0 || e.TotalBytes < uint64(samples[key]) || *e.Duration > uint64(flvWait/time.Second) {
			t.Fatalf("报告与接收端不符 %+v %v", e, samples)
		}
		delete(samples, key)
	}
}

// denyFlow 用同一份拒绝应答确保失败连接不会混入已授权的流量。
func denyFlow(h *harness.HookServer, path string) {
	h.SetHandler(path, harness.HookHandler{Headers: []harness.Header{hdr("Content-Type", "application/json")}, Body: []byte(`{"code":-1,"msg":"denied"}`)})
}

// TestFlowLiveDenied 验证 HTTP 和 WS 鉴权都被调用，拒绝后没有媒体流量。
func TestFlowLiveDenied(t *testing.T) {
	srv, h := flowServer(t)
	denyFlow(h, flowPlayPath)
	for _, scheme := range []string{"http", "ws"} {
		if _, err := liveSample(t.Context(), srv, scheme, "flv", flvClip); err == nil {
			t.Fatal("错误放行", scheme)
		}
	}
	hlsMustRecords(t, h, flowPlayPath, 2)
	if _, err := h.WaitFor(rtmpReportPath, 1, rtmpQuiet); err == nil {
		t.Fatal("拒绝后仍然上报")
	}
}
