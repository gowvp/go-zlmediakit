package rtmpmedia

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// cachedLen 在持锁状态下读出合并写缓冲里还没发出的包数。
func cachedLen(s *Stream) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pktCache.cache)
}

// bufferedStream 发布一路开了合并写的流，此时关键帧还留在缓冲里，返回发布者和流。
func bufferedStream(t *testing.T, name string) (*Publisher, *Stream) {
	t.Helper()
	var ms atomic.Int32
	ms.Store(400)
	pub, sub := publishMerge(t, mergeRegistry(&ms), name)
	sub.Close()
	p, ok := pub.(*Publisher)
	if !ok {
		t.Fatalf("意外的发布者类型 %T", pub)
	}
	if cachedLen(p.stream) == 0 {
		t.Fatal("开了合并写，关键帧应留在缓冲里")
	}
	return p, p.stream
}

// TestStreamClearCache_dropsBuffer 清缓存要同时清掉合并写缓冲，旧包不能混进下一批观众的画面。
func TestStreamClearCache_dropsBuffer(t *testing.T) {
	t.Parallel()
	_, s := bufferedStream(t, "clear")
	s.clearCache()
	if n := cachedLen(s); n != 0 {
		t.Fatalf("清缓存后缓冲里还剩 %d 个包", n)
	}
}

// TestStreamResetProxyTracks_dropsBuffer 重置代理轨道时要丢掉缓冲里上一台摄像头的包。
func TestStreamResetProxyTracks_dropsBuffer(t *testing.T) {
	t.Parallel()
	_, s := bufferedStream(t, "reset")
	if err := s.resetProxyTracks(); err != nil {
		t.Fatal(err)
	}
	if n := cachedLen(s); n != 0 {
		t.Fatalf("重置轨道后缓冲里还剩 %d 个包", n)
	}
}

// TestDetachProxy_flushesTail 直代理脱离时，缓冲里的尾包要先写进环再关环，已有观众不能少收包，直代理也要注销。
func TestDetachProxy_flushesTail(t *testing.T) {
	t.Parallel()
	cfg := ConfigFrom(config.New().Snapshot())
	cfg.MergeWriteMS = 400
	reg, mr := newMediaRegistry(cfg)
	tuple := media.MediaTuple{Vhost: testVhost, App: "live", Stream: "detach"}
	opt := media.ProtocolOption{EnableRTMP: true, EnableRTSP: true, EnableAudio: true, MaxTrack: 2}
	p, err := reg.PublishProxy(tuple, "rtmp://example.test/live/camera", opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(0)
	feed(t, p)
	native := p.stream.proxyRing
	tail, cached := cachedLen(p.stream), len(native.Cached())
	if tail == 0 {
		t.Fatal("开了合并写，尾包应留在缓冲里")
	}
	if !p.DetachProxy(media.SchemaRTMP) {
		t.Fatal("脱离应成功")
	}
	if got := len(native.Cached()); got != cached+tail {
		t.Fatalf("脱离前应把 %d 个缓冲包写进环，环里包数从 %d 变成 %d", tail, cached, got)
	}
	if n := cachedLen(p.stream); n != 0 {
		t.Fatalf("脱离后缓冲应为空，还剩 %d", n)
	}
	if mr.Find(media.SchemaRTMP, testVhost, "live", "detach") != nil {
		t.Fatal("直代理未注销")
	}
}

// TestDemandAdmit_noDeadlockWithSubscribe 按需输出清缓存时不能和观众订阅互相等锁：
// 一个协程反复订阅再退订（持流锁通知观众人数），另一个反复让推流端判定清缓存，必须在时限内结束。
func TestDemandAdmit_noDeadlockWithSubscribe(t *testing.T) {
	reg := NewServiceRegistry(func() Config { return Config{DirectProxy: true} }, Services{Media: media.NewRegistry(nil)})
	out := reg.RTCOutput(media.MediaTuple{Vhost: "__defaultVhost__", App: "live", Stream: "dead"}, media.ProtocolOption{RTMPDemand: true})
	o, ok := out.(*rtcOutput)
	if !ok {
		t.Fatalf("意外的输出类型 %T", out)
	}
	s := o.stream
	s.Subscribe().Close() // 预热：先建好环

	const rounds = 20000
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range rounds {
			s.Subscribe().Close()
		}
	}()
	go func() {
		defer wg.Done()
		for range rounds {
			s.demand.Admit(o.clearCache)
		}
	}()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("30 秒内两个协程没有结束，疑似死锁")
	}
}
