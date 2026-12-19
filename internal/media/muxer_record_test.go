package media

import (
	"slices"
	"sync"
	"testing"
)

// TestMuxerRecordHandoff 在实时帧持续写入时开始录制，核对每帧只写一次，停止后其它输出仍能收到数据。
func TestMuxerRecordHandoff(t *testing.T) {
	opt := allOptions()
	opt.EnableMP4 = false
	r := newRig(t, opt, nil)
	defer r.m.Close()
	r.addTracks(t, CodecH264, CodecG711A)
	r.publish(t, true)
	// 只发音频，避免新关键帧淘汰缓存，首帧的零时间戳作为基准。
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 128 {
			r.m.dispatch(g711Frame(uint64(i + 1)))
		}
	})
	wg.Go(func() { r.m.SetupRecord(OutputMP4, true, "", 0) })
	wg.Wait()
	out := r.out(t, OutputMP4)
	r.m.SetupRecord(OutputMP4, false, "", 0)
	live := r.out(t, OutputRTMP)
	if !slices.Equal(replayStamps(out), replayStamps(live)) {
		t.Fatalf("录制 %v 与实时输出 %v 不一致", replayStamps(out), replayStamps(live))
	}
	count, recorded := live.frameCount(), out.frameCount()
	r.m.dispatch(g711Frame(129))
	if live.frameCount() != count+1 || out.closed.Load() != 1 || out.frameCount() != recorded {
		t.Fatalf("停止后实时输出 %d，录制 %d，关闭 %d 次", live.frameCount(), out.frameCount(), out.closed.Load())
	}
}

// replayStamps 提取音频时间戳，用连续编号同时发现缓存与实时交接处的漏帧和重复帧。
func replayStamps(out *fakeOutput) []uint64 {
	var stamps []uint64
	for _, f := range out.frames {
		if f.Codec == CodecG711A && f.DTS > 0 {
			stamps = append(stamps, f.DTS)
		}
	}
	return stamps
}
