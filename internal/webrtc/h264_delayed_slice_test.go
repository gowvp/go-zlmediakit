package webrtc

import (
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// 允许超长：逐一核对连续切片和晚到切片的输出时戳与 Marker。
// TestH264DelayedSliceMarker 核对次切片晚于静默计时器时，同一接入单元只能有一个 RTP Marker。
func TestH264DelayedSliceMarker(t *testing.T) {
	for _, delayed := range []bool{false, true} {
		name := "contiguous"
		if delayed {
			name = "late_after_quiet_timer"
		}
		t.Run(name, func(t *testing.T) {
			maker, err := rtp.NewMaker(rtp.MakerConfig{MTU: 1400, SampleRate: 90000, PayloadType: 96, Seq: 1})
			if err != nil {
				t.Fatal(err)
			}
			dec := rtp.NewOwnedH264Decoder()
			tr := sliceTrack(t)
			a := maker.Make(media.TrackVideo, []byte{0x65, 0x80}, false, 100)
			b := maker.Make(media.TrackVideo, []byte{0x65, 0x32}, true, 100)
			var got []*rtp.Packet
			for i, p := range []*rtp.Packet{a, b} {
				frames, key := dec.Input(p)
				if len(frames) != 1 || frames[0].PTS != 100 || frames[0].Decodable() != (i == 0) || key != (i == 0) {
					t.Fatalf("RTP input %d decodes unexpectedly: %+v", i, frames)
				}
				got = append(got, tr.encode(frames[0])...)
				if i == 0 && delayed {
					// 注入同一画面的次切片在真实静默计时器到期之后才到达的情况。
					timer := time.NewTimer(sliceQuietTime)
					<-timer.C
					got = append(got, tr.flushH264()...)
				}
			}
			got = append(got, tr.flushH264()...)
			markers := 0
			for i, p := range got {
				t.Logf("output [%d] stamp=%d marker=%t seq=%d", i, p.Stamp(), p.Mark(), p.Seq())
				if p.Mark() {
					markers++
				}
			}
			if markers != 1 {
				t.Errorf("same picture has %d markers, expected exactly one", markers)
			}
		})
	}
}

// TestH264TailSourceClose 核对源结束时完整尾帧可以发出，明确还有后续切片时不提前结束。
func TestH264TailSourceClose(t *testing.T) {
	for _, boundary := range []media.H264Boundary{media.H264BoundaryUnknown, media.H264BoundaryEnd, media.H264BoundaryMore} {
		tr := sliceTrack(t)
		packets := tr.encode(media.Frame{Codec: media.CodecH264, PTS: 100, Data: []byte{0x41, 0x80}, H264Boundary: boundary})
		packets = append(packets, tr.flushH264()...)
		if boundary == media.H264BoundaryMore {
			if len(packets) != 0 {
				t.Fatalf("incomplete frame should not be closed: %v", packets)
			}
			continue
		}
		if len(packets) != 1 || !packets[0].Mark() {
			t.Fatalf("complete tail should be flushed: %v", packets)
		}
	}
}
