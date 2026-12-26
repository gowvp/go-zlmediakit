package conformance

import (
	"context"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// streamTransport 让同一直播源的 12 个读者同时接入并解码，避免单独开流掩盖同源订阅错误。
func streamTransport(t *testing.T, srv harness.Server) map[string][]harness.ProbeStream {
	t.Helper()
	var wg sync.WaitGroup
	var mu sync.Mutex
	out := map[string][]harness.ProbeStream{}
	for ext, clip := range map[string]func(io.Reader) ([]byte, error){"flv": flvClip, "mp4": mp4Clip, "ts": tsClip} {
		for _, scheme := range []string{"http", "https", "ws", "wss"} {
			wg.Go(func() {
				key := scheme + "-" + ext
				sample, err := liveSample(t.Context(), srv, scheme, ext, clip)
				if err != nil {
					t.Errorf("%s 采集失败 %v", key, err)
					return
				}
				tracks, err := flvProbe(t, sample)
				if err != nil || len(tracks) != 2 {
					t.Errorf("%s 解码失败 %v %v", key, err, tracks)
					return
				}
				t.Log(key, len(sample), tracks)
				mu.Lock()
				out[key] = tracks
				mu.Unlock()
			})
		}
	}
	wg.Wait()
	return out
}

// TestRTMPTransport 用 RTMPS 真推 HEVC 与 AAC，同时检查四种播放方式及断开后的跨协议重新接入。
func TestRTMPTransport(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "发布 HEVC 并从各入口取流", Start: harness.StartOptions{
		EnableRTMPS: true, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("protocol", "continue_push_ms", "0")},
	}})
	c.Doc("加密推流后的并发解码", func(srv harness.Server) (any, error) {
		path := "/live/flv41"
		url := "rtmps://" + harness.ServerAddr(srv, srv.Ports().Shell) + path
		push, err := harness.PushRTMP(t.Context(), url, harness.StreamSpec{Video: "h265", Audio: "aac", Width: 320, Height: 240, FPS: 25, SampleRate: 44100})
		if err != nil {
			return nil, err
		}
		defer func() {
			if err := push.Stop(); err != nil {
				t.Errorf("推流结束 %v %s", err, push.Logs())
			}
		}()
		waitTracksReady(t, srv, "flv41")
		out := streamTransport(t, srv)
		probeCodecPlayback(t, "rtsp://"+harness.ServerAddr(srv, srv.Ports().RTSP)+path, "tcp", harness.StreamSpec{Video: "h265", Audio: "aac"})
		if err := push.Stop(); err != nil {
			return nil, err
		}
		for _, schema := range []string{"rtmp", "rtsp", "ts", "fmp4"} {
			waitRecordSource(t, srv, "flv41", schema, false)
		}
		return out, srv.Alive()
	})
}

// TestRTMPEarlyReader 在缺流回调到达后才发布，确认先到的 HTTPS 观众无需重试就能收到可解码的双轨。
func TestRTMPEarlyReader(t *testing.T) {
	harness.RequireFFmpeg(t)
	h := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "先播放再推流", Start: harness.StartOptions{Hook: h, HookNames: []string{"on_stream_not_found"}}})
	c.Doc("缺流等待后开始播放", func(srv harness.Server) (any, error) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		type clip struct {
			sample []byte
			err    error
		}
		done := make(chan clip, 1)
		go func() {
			sample, err := liveSample(ctx, srv, "https", "flv", flvClip)
			done <- clip{sample, err}
		}()
		if _, err := h.WaitFor("/index/hook/on_stream_not_found", 1, rtmpReportWait); err != nil {
			return nil, err
		}
		push, err := harness.PushRTMP(ctx, "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/flv41", mediaTracksStreams[0].spec)
		if err != nil {
			return nil, err
		}
		defer func() {
			if err := push.Stop(); err != nil {
				t.Errorf("推流结束 %v", err)
			}
		}()
		got := <-done
		if got.err != nil {
			return nil, got.err
		}
		return flvProbe(t, got.sample)
	})
}

// TestRTMPResume 在发布端异常退出后跨 TLS 续推，原读者必须收到后续帧。再次断开后等到保留期结束，再验证可同名重建。
func TestRTMPResume(t *testing.T) {
	const hold = 4 * time.Second
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "发布后断线并跨 TLS 重连", Start: harness.StartOptions{
		EnableRTMPS: true, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("protocol", "continue_push_ms", fmt.Sprint(hold.Milliseconds()))},
	}})
	c.Doc("原连接收到续推的音视频", func(srv harness.Server) (any, error) {
		const name = "resume"
		pub, player := edgePair(t, srv, false, name)
		pub.Close()
		shellWaitFor(t, "只剩播放器", func() bool { return len(edgeSessions(t, srv)) == 1 })
		if !streamOnline(srv, name) {
			return nil, fmt.Errorf("断线后立刻注销")
		}
		next := edgeDial(t, srv, true, name, false)
		sendTrackBatch(t, next, edgeBatchSize, 2*edgeBatchSize)
		got := edgeReceive(player)
		if got[0] == 0 || got[1] == 0 || player.Closed() || player.Err() != nil {
			return nil, fmt.Errorf("原播放器未收到续推 %v %v", got, player.Err())
		}
		at := time.Now()
		next.Close()
		waitRecordSource(t, srv, name, "rtmp", false)
		if time.Since(at) < hold {
			return nil, fmt.Errorf("保留期未满已注销 %v", time.Since(at))
		}
		mediaClosed(t, player)
		again, viewer := edgePair(t, srv, false, name)
		edgeMore(again, 1)
		after := edgeReceive(viewer)
		if after[0] == 0 || after[1] == 0 {
			return nil, fmt.Errorf("过期重建失败 %v", after)
		}
		edgeClose(t, srv, name)
		return []any{got, after}, srv.Alive()
	})
}
