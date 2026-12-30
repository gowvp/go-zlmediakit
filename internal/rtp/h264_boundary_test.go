package rtp

import (
	"github.com/gowvp/go-zlmediakit/internal/media"
	"testing"
)

// TestH264Boundary 检查 STAP-A 多 NAL 和 FU-A 最后分片才传递接入单元结束。
func TestH264Boundary(t *testing.T) {
	maker, err := NewMaker(MakerConfig{MTU: 1400, SampleRate: 90000, PayloadType: 96, Seq: 1})
	if err != nil {
		t.Fatal(err)
	}
	dec := NewOwnedH264Decoder()
	// STAP-A 含两片，只有末个 NAL 继承 RTP 结束标记。
	fs, key := dec.Input(maker.Make(media.TrackVideo, []byte{0x78, 0, 2, 0x65, 0x80, 0, 2, 0x65, 0x32}, true, 100))
	if len(fs) != 2 || fs[0].H264Boundary != media.H264BoundaryMore || fs[1].H264Boundary != media.H264BoundaryEnd {
		t.Fatalf("STAP-A boundary %+v GOP=%t", fs, key)
	}
	// FU-A 起止分片属于同一 NAL，不是两张画面。
	fs, key = dec.Input(maker.Make(media.TrackVideo, []byte{0x7c, 0x85, 0x80, 0x22}, false, 200))
	if len(fs) != 0 {
		t.Fatalf("FU-A start output %+v GOP=%t", fs, key)
	}
	fs, key = dec.Input(maker.Make(media.TrackVideo, []byte{0x7c, 0x45, 0x55}, false, 200))
	if len(fs) != 1 || fs[0].H264Boundary != media.H264BoundaryMore {
		t.Fatalf("FU-A non-final NAL %+v GOP=%t", fs, key)
	}
	fs, key = dec.Input(maker.Make(media.TrackVideo, []byte{0x65, 0x32}, true, 200))
	if len(fs) != 1 || fs[0].H264Boundary != media.H264BoundaryEnd {
		t.Fatalf("final slice %+v GOP=%t", fs, key)
	}
}
