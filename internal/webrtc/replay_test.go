package webrtc

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestReplayPace 分组注入首片、同帧后续片与音频。只允许缓存中当前视频轨的新图像引入等待。
func TestReplayPace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := replayPacer{left: 10, index: 7}
		start := time.Now()
		for i, f := range []media.Frame{
			{Codec: media.CodecH264, Index: 7, Data: []byte{0x67, 0x42}},
			{Codec: media.CodecH264, Index: 7, Data: []byte{0x41, 0x80}},
			{Codec: media.CodecH264, Index: 7, DTS: 20, Data: []byte{0x65, 0x80}},
			{Codec: media.CodecH264, Index: 7, DTS: 40, Data: []byte{0x41, 0x80}},
			{Codec: media.CodecH264, Index: 7, DTS: 60, Data: []byte{0x41, 0x80}},
			{Codec: media.CodecH264, Index: 7, DTS: 60, Data: []byte{0x41, 0x30}},
			{Codec: media.CodecOpus, Index: 8, DTS: 80},
			{Codec: media.CodecH264, Index: 8, DTS: 80, Data: []byte{0x41, 0x80}},
			{Codec: media.CodecH264, Index: 7, DTS: 80, Data: []byte{0x41, 0x80}},
			{Codec: media.CodecH264, Index: 7, DTS: 80, Data: []byte{0x41, 0x80}},
			{Codec: media.CodecH264, Index: 7, DTS: 100, Data: []byte{0x41, 0x80}},
		} {
			var want time.Duration
			if i >= 8 {
				want = replayInterval
			}
			if !clock.wait(t.Context(), nil, f) || time.Since(start) != want {
				t.Fatalf("第 %d 项等待 %v，预期 %v", i, time.Since(start), want)
			}
		}
	})
}

// TestReplayBudget 按环的容量上限模拟大批历史，确认等待不会随帧数无界增长，也不会带到直播段。
func TestReplayBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := replayPacer{left: 1024, index: 7}
		f := media.Frame{Codec: media.CodecH264, Index: 7, Data: []byte{0x65, 0x80}}
		start := time.Now()
		for i := range 1024 {
			f.DTS = uint64(i)
			if !clock.wait(t.Context(), nil, f) {
				t.Fatal("播放意外中断")
			}
		}
		d := time.Since(start)
		if d <= 0 || d > replayBudget {
			t.Fatal("缓存等待超出预算", d)
		}
		f.DTS++
		if !clock.wait(t.Context(), nil, f) || time.Since(start) != d {
			t.Fatal("实时帧受到了缓存等待影响")
		}
	})
}

// TestReplayCancel 等待期间断开或被踢时不能继续发送旧画面，也不能等完整个缓存才结束。
func TestReplayCancel(t *testing.T) {
	for _, kick := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			kicked := make(chan struct{})
			clock := replayPacer{left: 10, index: 7}
			f := media.Frame{Codec: media.CodecH264, Index: 7, Data: []byte{0x65, 0x80}}
			for i := range replayLead {
				f.DTS = uint64(i)
				if !clock.wait(ctx, kicked, f) {
					t.Fatal("首包前中断")
				}
			}
			f.DTS++
			start := time.Now()
			done := make(chan bool, 1)
			go func() { done <- clock.wait(ctx, kicked, f) }()
			synctest.Wait()
			if kick {
				close(kicked)
			} else {
				cancel()
			}
			if <-done || time.Since(start) != 0 {
				t.Fatal("未及时停止缓存回放")
			}
		})
	}
}

// TestFirstIDRBatch 先注入缺关键帧的历史，再用两片 IDR 检查完整时立即出包，之后恢复原有合批。
func TestFirstIDRBatch(t *testing.T) {
	maker, err := rtp.NewMaker(rtp.MakerConfig{Seq: 1, MTU: 1200, SampleRate: 90000, PayloadType: 102})
	if err != nil {
		t.Fatal(err)
	}
	tr := playTrack{codec: media.CodecH264, playback: true, encode: func(media.Frame) []*rtp.Packet { return nil }}
	p := maker.Make(media.TrackVideo, []byte{0x41, 0x80}, true, 0)
	// SPS/PPS 后遇到 P 帧也会置上 KeyStart，但它还不能独立解码。
	p.KeyStart = true
	if err := tr.write(media.Frame{Codec: media.CodecH264, Data: []byte{0x41, 0x80}}); err != nil {
		t.Fatal(err)
	}
	key := maker.Make(media.TrackVideo, []byte{0x65, 0x80}, false, 67)
	key.KeyStart = true
	tail := maker.Make(media.TrackVideo, []byte{0x65, 0x30}, true, 67)
	if len(tr.batch(p)) != 0 || !slices.Equal(tr.batch(key), []*rtp.Packet{p}) {
		t.Fatal("预备帧或第一片发送顺序不对")
	}
	tr.started = true
	if err := tr.write(media.Frame{Codec: media.CodecH264, Data: []byte{0x65, 0x80}, DTS: 67}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tr.batch(tail), []*rtp.Packet{key, tail}) || len(tr.pending) != 0 {
		t.Fatal("首个完整 IDR 仍在等下一帧")
	}
	next := maker.Make(media.TrackVideo, []byte{0x65, 0x80}, true, 134)
	next.KeyStart = true
	if len(tr.batch(next)) != 0 {
		t.Fatal("后续直播不应跳过合批")
	}
}

// TestFirstIDRUnchanged 已有缓存、低延迟和显式合批继续使用原来的发包时机。
func TestFirstIDRUnchanged(t *testing.T) {
	maker, err := rtp.NewMaker(rtp.MakerConfig{Seq: 1, MTU: 1200, SampleRate: 90000, PayloadType: 102})
	if err != nil {
		t.Fatal(err)
	}
	k := maker.Make(media.TrackVideo, []byte{0x65, 0x80}, true, 67)
	k.KeyStart = true
	for _, tr := range []playTrack{
		{codec: media.CodecH264, playback: true},
		{codec: media.CodecH264, playback: true, started: true, lowLatency: true},
		{codec: media.CodecH264, playback: true, started: true, mergeMS: 100},
		{codec: media.CodecH265, playback: true, started: true},
		{codec: media.CodecH264, started: true},
	} {
		tr.encode = func(media.Frame) []*rtp.Packet { return nil }
		if err := tr.write(media.Frame{Codec: tr.codec, Data: []byte{0x65, 0x80}, DTS: 67}); err != nil {
			t.Fatal(err)
		}
		if len(tr.batch(k)) != 0 {
			t.Fatal("不该提前发出关键帧")
		}
	}
}
