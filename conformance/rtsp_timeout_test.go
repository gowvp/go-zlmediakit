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

// TestRTSPLimits 反复 OPTIONS 不能延长握手，已登记的发布则从最后一次收包计算保活。
// 官方按管理定时器轮询，允许断开时间比阈值晚两秒，另给网络传输留半秒。
func TestRTSPLimits(t *testing.T) {
	srv := reportServer(t)
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	c, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = c.Close() // 尽力清理：保证握手失败也能释放连接
	}()
	start := time.Now()
	for i := 1; i <= 18; i++ {
		if err := c.Write(rtspwire.Request("OPTIONS", "rtsp://"+addr+"/live/options", i, nil, "")); err != nil {
			t.Fatal(err)
		}
		if r, err := c.ReadResponse(time.Second); err != nil || r.Status != 200 {
			t.Fatalf("OPTIONS %+v %v", r, err)
		}
		if c.IsClosed(200 * time.Millisecond) {
			break
		}
	}
	if elapsed := time.Since(start); elapsed < 950*time.Millisecond || elapsed > 3500*time.Millisecond {
		t.Errorf("只发 OPTIONS 耗时 %v", elapsed)
	} else {
		t.Logf("只发 OPTIONS 耗时 %v", elapsed)
	}
	pub := openReportPeer(t, addr, "tcp", true)
	if err := pub.audio(10); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	if !pub.c.IsClosed(4500*time.Millisecond) || time.Since(start) < 1900*time.Millisecond {
		t.Fatalf("停止推流后耗时 %v", time.Since(start))
	}
	t.Logf("停止推流后耗时 %v", time.Since(start))
}
