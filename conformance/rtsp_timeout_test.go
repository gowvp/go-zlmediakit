package conformance

import (
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

// TestTCPPlayKeepAlive 缩短保活时间，让只收媒体的 TCP 观众在测试中跨过读超时。
func TestTCPPlayKeepAlive(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "发布和停止 live/keep109", Start: harness.StartOptions{
		ExtraOverlays: []harness.ConfigOverlay{{Section: "rtsp", Key: "keepAliveSecond", Value: "1"}},
	}})
	c.Doc("超过保活时间后仍收到视频 RTP", func(srv harness.Server) (any, error) {
		push, err := harness.PushRTMP(t.Context(), "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/keep109", harness.StreamSpec{Video: "h264", Audio: "aac", FPS: 25})
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() {
			if err := push.Stop(); err != nil {
				t.Errorf("停止推流失败 %v %s", err, push.Logs())
			}
		})
		if ok, tracks := waitMediaInfoTracks(srv, "keep109"); !ok || len(tracks) != 2 {
			t.Fatalf("RTSP 双轨未登记 %s", push.Logs())
		}
		checkSilentPlayer(t, harness.ServerAddr(srv, srv.Ports().RTSP))
		return true, srv.Alive()
	})
}

// checkSilentPlayer 在 PLAY 后只读不写，避免客户端发出的保活请求掩盖服务端误断。
func checkSilentPlayer(t *testing.T, addr string) {
	t.Helper()
	const (
		// 观察两个保活周期，给单次读包和整个循环都设上限。
		observe = 2 * time.Second
		maxWait = 5 * time.Second
	)
	url := "rtsp://" + addr + "/live/keep109"
	p, err := rtspwire.NewPlayer(addr, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = p.Close() // 尽力清理：结束测试后释放连接
	}()
	_, base, err := p.Describe()
	if err != nil {
		t.Fatal(err)
	}
	ch, err := p.Setup(strings.TrimSuffix(base, "/")+"/trackID=0", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Play(url); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for time.Since(start) < maxWait {
		f, err := p.ReadFrame(observe)
		if err != nil {
			t.Fatalf("只收流 %v 后断开 %v", time.Since(start), err)
		}
		if f.Channel == ch && len(f.Data) > 12 && time.Since(start) >= observe {
			return
		}
	}
	t.Fatal("未收到跨过保活周期的视频包")
}
