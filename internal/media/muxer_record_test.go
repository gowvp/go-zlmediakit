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

// TestMuxerRecordUnavailable 检查没有输出工厂或流已关闭时不能报告开启成功。
func TestMuxerRecordUnavailable(t *testing.T) {
	r := newRig(t, ProtocolOption{MaxTrack: 2}, nil)
	empty := NewMuxer(r.m.Tuple(), r.m.Option(), nil, r.m.cfg, MuxerEvents{})
	defer empty.Close()
	r.m.Close()
	for _, m := range []*Muxer{empty, r.m} {
		for _, kind := range []OutputKind{OutputHLSFMP4, OutputFMP4, OutputTS} {
			if m.SetupRecord(kind, true, "", 0) || m.IsRecording(kind) {
				t.Errorf("%s 输出实际不可用，接口却返回成功", kind)
			}
		}
	}
}

// liveRecordOrigin 模拟复用器的真实推流来源，便于区分同名串流。
type liveRecordOrigin struct {
	*fakeOrigin
	mux *Muxer
}

// Muxer 返回当前推流的复用器，供控制接口识别输出归属。
func (o liveRecordOrigin) Muxer() *Muxer { return o.mux }

// TestSourceRecordContainers 模拟推流时自动登记两种容器，停止后重新开启，再确认不会误关同名异源输出。
func TestSourceRecordContainers(t *testing.T) {
	r := newRig(t, ProtocolOption{MaxTrack: 2}, nil)
	reg := newTestRegistry(false, 0)
	o := liveRecordOrigin{&fakeOrigin{}, r.m}
	r.m.SetOrigin(o)
	register := func(schema string, origin Origin) *Source {
		src := NewSource(schema, r.m.Tuple(), false, nil)
		src.SetOrigin(origin)
		if err := reg.Register(src); err != nil {
			t.Fatal(err)
		}
		return src
	}
	src := register(SchemaRTMP, o)
	for _, kind := range []OutputKind{OutputTS, OutputFMP4} {
		auto := register(string(kind), o)
		if !src.IsOutputRecording(kind) || !src.SetupRecord(kind, true, "", 0) {
			t.Fatalf("%s 自动输出不可见", kind)
		}
		if !src.SetupRecord(kind, false, "", 0) || src.IsOutputRecording(kind) || auto.Unregister() {
			t.Fatalf("%s 没有注销", kind)
		}
		other := register(string(kind), &fakeOrigin{})
		if src.IsOutputRecording(kind) || src.SetupRecord(kind, true, "", 0) {
			t.Fatalf("%s 误认同名源", kind)
		}
		src.SetupRecord(kind, false, "", 0)
		if !other.Unregister() {
			t.Fatalf("%s 误关同名源", kind)
		}
		if !src.SetupRecord(kind, true, "", 0) || !src.IsOutputRecording(kind) {
			t.Fatalf("%s 未能重新开启", kind)
		}
	}
	r.m.Close()
	if len(reg.List("", "", "", "")) != 1 || src.SetupRecord(OutputTS, true, "", 0) {
		t.Fatal("关流后仍有直播输出")
	}
}

// TestContainerCloseDuringRegister 模拟登记回调同步关流，验证回调返回后不能遗留已失去来源的输出。
func TestContainerCloseDuringRegister(t *testing.T) {
	r := newRig(t, ProtocolOption{MaxTrack: 2}, nil)
	reg := newTestRegistry(false, 0)
	o := liveRecordOrigin{&fakeOrigin{}, r.m}
	r.m.SetOrigin(o)
	src := NewSource(SchemaRTMP, r.m.Tuple(), false, nil)
	src.SetOrigin(o)
	if err := reg.Register(src); err != nil {
		t.Fatal(err)
	}
	stop := reg.Changed.Subscribe(func(e ChangedEvent) {
		if e.Regist && e.Source.Schema() == SchemaTS {
			r.m.Close()
		}
	})
	defer stop()
	if src.SetupRecord(OutputTS, true, "", 0) || src.IsOutputRecording(OutputTS) {
		t.Fatal("登记回调关流后仍存在直播源")
	}
}
