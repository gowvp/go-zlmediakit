package media

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// probeResult 一次传回结果和错误，方便验证取消和正常到期各自的返回。
type probeResult struct {
	frames []FrameInfo
	err    error
}

// beginProbe 等待探测进入阻塞状态再喂帧，避免用真实时间猜测启动次序。
func beginProbe(ctx context.Context, m *Muxer, ms uint32) <-chan probeResult {
	result := make(chan probeResult, 1)
	go func() {
		frames, err := m.Probe(ctx, ms)
		result <- probeResult{frames, err}
	}()
	synctest.Wait()
	return result
}

// TestMuxerProbe 用受控时间触发各窗口，确认没有多余读者、残留采样或跨流清理。
func TestMuxerProbe(t *testing.T) {
	t.Run("zero", func(t *testing.T) {
		m := NewMuxer(MediaTuple{}, allOptions(), nil, MuxerConfig{}, MuxerEvents{})
		defer m.Close()
		if frames, err := m.Probe(t.Context(), 0); err != nil || len(frames) != 0 || m.probe != nil {
			t.Fatalf("零窗口未结束 %v %v", frames, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := m.Probe(ctx, 100); !errors.Is(err, context.Canceled) || m.probe != nil {
			t.Fatalf("已取消的请求启动了采样 %v", err)
		}
	})
	t.Run("parallel", func(t *testing.T) { synctest.Test(t, testProbeParallel) })
	t.Run("cancel", func(t *testing.T) { synctest.Test(t, testProbeCancel) })
	t.Run("close", func(t *testing.T) { synctest.Test(t, testProbeClose) })
	t.Run("reuse", func(t *testing.T) { synctest.Test(t, testProbeReuse) })
}

// testProbeParallel 验证并行窗口只取各自持有槽位时的帧，另一路同名流不受影响。
func testProbeParallel(t *testing.T) {
	a, b := newRig(t, allOptions(), nil), newRig(t, allOptions(), nil)
	defer a.m.Close()
	defer b.m.Close()
	first := beginProbe(t.Context(), a.m, 20)
	other := beginProbe(t.Context(), b.m, 30)
	a.m.onFrame(g711Frame(10))
	second := beginProbe(t.Context(), a.m, 40)
	a.m.onFrame(g711Frame(11))
	a.timers.live()[0].f()
	a.m.onFrame(g711Frame(12))
	b.m.onFrame(g711Frame(13))
	a.timers.live()[1].f()
	b.timers.fire()
	for stamp, ch := range map[int64]<-chan probeResult{10: first, 11: second, 13: other} {
		if r := <-ch; r.err != nil || len(r.frames) != 1 || r.frames[0].DTS != stamp {
			t.Fatalf("期望仅收到 %d，实际 %v", stamp, r)
		}
	}
}

// testProbeCancel 取消后立即丢弃采样数据，旧时限只清原来的流，不能重复完成已退出的请求。
func testProbeCancel(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	defer r.m.Close()
	ctx, cancel := context.WithCancel(t.Context())
	ch := beginProbe(ctx, r.m, 100)
	r.m.onFrame(g711Frame(11))
	cancel()
	if got := <-ch; !errors.Is(got.err, context.Canceled) || got.frames != nil || r.m.probe != nil {
		t.Fatalf("取消未卸载 %v", got)
	}
	next := beginProbe(t.Context(), r.m, 200)
	r.timers.live()[0].f()
	r.m.onFrame(g711Frame(12))
	r.timers.live()[1].f()
	if got := <-next; got.err != nil || got.frames != nil || len(ch) != 0 {
		t.Fatalf("旧窗口清理失败 %v", got)
	}
}

// testProbeClose 保留关闭前的帧，后续输入不得落入已关流的采样。
func testProbeClose(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	ch := beginProbe(t.Context(), r.m, 50)
	r.m.onFrame(g711Frame(123))
	r.m.Close()
	r.m.onFrame(g711Frame(456))
	r.timers.fire()
	if got := <-ch; got.err != nil || len(got.frames) != 1 || got.frames[0].DTS != 123 || r.m.probe != nil {
		t.Fatalf("关闭后的采样错误 %v", got)
	}
}

// testProbeReuse 每轮都从零计时并独立生成静音摘要，采样不能触发帧环或改变读者数。
func testProbeReuse(t *testing.T) {
	mute, err := NewMuteAudio()
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, allOptions(), nil)
	defer r.m.Close()
	for i := range 2 {
		ch := beginProbe(t.Context(), r.m, 50)
		r.clk.advance(20 * time.Millisecond)
		stamp := int64(i+1) * muteFrameMS
		r.m.onFrame(mute.Feed(uint64(stamp))[0])
		r.timers.live()[i].f()
		want := FrameInfo{Codec: CodecAAC, Index: 65535, DTS: stamp, PTS: stamp, FrameSize: uint32(len(muteADTS)), RecvStamp: 20}
		if got := <-ch; got.err != nil || len(got.frames) != 1 || got.frames[0] != want {
			t.Fatalf("静音帧错误 %v", got)
		}
		if r.m.probe != nil || r.m.ring.Load() != nil || r.m.TotalReaders() != 0 {
			t.Fatal("结束后有遗留采样或调用改变了读者数")
		}
	}
}
