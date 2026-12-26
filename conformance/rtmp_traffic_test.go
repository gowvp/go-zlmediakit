package conformance

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// trafficSeconds 覆盖默认 15 秒保活时间，让慢端、空闲连接和正常观众处于同一观察窗口。
	trafficSeconds = 20
	// trafficMinFrames 给首个 GOP 预留一秒，仍要求持续解码。
	trafficMinFrames = 15 * (trafficSeconds - 1)
)

// slowHTTPReader 只读文件头，随后保留连接，让慢端与正常播放并存。
func slowHTTPReader(t *testing.T, srv harness.Server, name string) io.ReadCloser {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.HTTPBaseURL()+"/live/"+name+".live.flv", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() }) // 尽力清理：测试失败时也关闭慢端
	var header [9]byte
	if _, err := io.ReadFull(resp.Body, header[:]); err != nil || string(header[:3]) != "FLV" {
		t.Fatalf("慢端未收到 FLV %v %v", header, err)
	}
	return resp.Body
}

// readTraffic 实际解码完整的 20 秒音视频，并核对帧数和时间进度，避免仅建连便通过。
func readTraffic(t *testing.T, srv harness.Server, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), (trafficSeconds+15)*time.Second)
	defer cancel()
	url := "https://" + harness.ServerAddr(srv, srv.Ports().HTTPS) + "/live/" + name + ".live.flv"
	out, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-xerror", "-analyzeduration", "1000000", "-tls_verify", "0", "-i", url, "-t", fmt.Sprint(trafficSeconds), "-map", "0:v:0", "-map", "0:a:0", "-progress", "pipe:1", "-f", "null", "-").CombinedOutput()
	frames, micros := progressInt(string(out), "frame"), progressInt(string(out), "out_time_us")
	if err != nil || frames < trafficMinFrames || micros < (trafficSeconds-1)*1_000_000 || !strings.Contains(string(out), "progress=end") {
		t.Errorf("%s 播放失败 %v %s", name, err, out)
	}
	t.Logf("%s HTTPS 解码 %d 帧 %d 微秒", name, frames, micros)
}

// TestRTMPTraffic 两路推流各保留一个慢端，并发播放、关流，最后核对发布者和观众都已回收。
func TestRTMPTraffic(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "并发播放和关闭两路直播"})
	c.Doc("慢端不阻塞其他流，关流回收连接", func(srv harness.Server) (any, error) {
		names := []string{"loadA", "loadB"}
		var wg sync.WaitGroup
		var slow []io.ReadCloser
		for _, name := range names {
			push, err := harness.PushRTMP(t.Context(), "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/"+name, mediaTracksStreams[0].spec)
			if err != nil {
				return nil, err
			}
			t.Cleanup(func() {
				if err := push.Stop(); err != nil {
					t.Logf("服务端关流后推流端退出 %v", err)
				}
			})
			waitTracksReady(t, srv, name)
			slow = append(slow, slowHTTPReader(t, srv, name))
			wg.Go(func() { readTraffic(t, srv, name) })
		}
		wg.Wait()
		closeTraffic(t, srv, names)
		for _, reader := range slow {
			if err := reader.Close(); err != nil {
				return nil, err
			}
		}
		for _, name := range names {
			waitRecordSource(t, srv, name, "rtmp", false)
		}
		shellWaitFor(t, "释放推流会话", func() bool { return len(edgeSessions(t, srv)) == 0 })
		return len(names), srv.Alive()
	})
}

// closeTraffic 用并行子测试同时关闭两路流，等两个接口都返回后再检查连接回收。
func closeTraffic(t *testing.T, srv harness.Server, names []string) {
	t.Helper()
	t.Run("并发关闭", func(t *testing.T) {
		for _, name := range names {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := shellAPI(t, srv, "close_streams", append(edgeQuery(name), "force", "1")...)
				if r["count_closed"] != float64(1) {
					t.Errorf("关闭 %s 失败 %v", name, r)
				}
			})
		}
	})

}

// TestRTMPClusterNone 回源只屏蔽拉流的无人通知。本地发布仍要通知，不能用整个集群开关屏蔽。
func TestRTMPClusterNone(t *testing.T) {
	harness.RequireFFmpeg(t)
	h := harness.StartHookServer(t)
	source := harness.StartServer(t, harness.StartOptions{})
	proxyCamera(t, source, "rtmp")
	opt := muxerNoneReaderOptions("0")
	opt.NeedsLocal = true
	opt.Start.Hook = h
	opt.Start.HookNames = append(opt.Start.HookNames, "on_stream_not_found")
	origin := "rtmp://" + originHost(t, source.Ports().RTMP) + "/%s/%s"
	opt.Start.ExtraOverlays = append(opt.Start.ExtraOverlays, hlsOverlay("cluster", "origin_url", origin))
	c := harness.NewCase(t, opt)
	srv := pushNoneReader(t, c)
	proxyDecode(t, srv, "camerartmp")
	waitRecordSource(t, srv, "camerartmp", "rtmp", false)
	c.HookWait(muxerNoneReaderHook, 1, flvWait, noneReaderHookRules()...)
	if _, err := h.WaitFor(muxerNoneReaderHook, 2, rtmpQuiet); err == nil || len(h.Records()) != 1 {
		t.Fatal("回源触发了额外的缺流或无人观看通知")
	}
	if !streamOnline(srv, "none_reader") {
		t.Fatal("本地推流意外结束")
	}
}

// TestRTMPLateClose 检查默认值、热启回源与清空回源，迟到的关流响应不得踢掉已经进场的观众。
// 允许超长：同一台服务热改三次，每轮依次检查观众进入、延迟响应、观众离开和最终关流，按时间顺序写便于核对。
func TestRTMPLateClose(t *testing.T) {
	const delay = 2 * time.Second
	h := harness.StartHookServer(t)
	opt := muxerNoneReaderOptions("0")
	opt.NeedsLocal = true
	opt.Start.Hook = h
	c := harness.NewCase(t, opt)
	h.SetHandler(muxerNoneReaderHook, harness.HookHandler{Delay: delay, Body: []byte(`{"code":0,"close":true}`)})
	c.Doc("迟到的关流通知", func(srv harness.Server) (any, error) {
		var out []any
		for i, origin := range []string{"", "rtmp://127.0.0.1/%s/%s", ""} {
			if i > 0 {
				rtmpApply(t, srv, "cluster.origin_url", origin)
			}
			cfg := shellAPI(t, srv, "getServerConfig")["data"].([]any)[0].(map[string]any)
			if cfg["cluster.origin_url"] != origin {
				return nil, fmt.Errorf("回源配置未生效 %v", cfg["cluster.origin_url"])
			}
			name := fmt.Sprintf("late%d", i)
			pub := rtmpPublisher(t, srv, name)
			for _, batch := range []string{"meta", "config", "key", "audio"} {
				rtmpBatch(t, pub, batch)
			}
			if _, err := h.WaitFor(muxerNoneReaderHook, 1+i*2, flvWait); err != nil {
				return nil, err
			}
			viewer := mediaViewer(t, srv, name)
			if !edgeHold(delay+rtmpQuiet, func() bool { return streamOnline(srv, name) }) {
				return nil, fmt.Errorf("误关在播流 %s", name)
			}
			edgeMore(pub, 0)
			got := edgeReceive(viewer)
			if got[0] == 0 || got[1] == 0 {
				return nil, fmt.Errorf("原观众断流 %v", got)
			}
			viewer.Close()
			if _, err := h.WaitFor(muxerNoneReaderHook, 2+i*2, flvWait); err != nil {
				return nil, err
			}
			waitRecordSource(t, srv, name, "rtmp", false)
			mediaClosed(t, pub)
			out = append(out, []any{origin, len(h.Records())})
		}
		return out, srv.Alive()
	})
}
