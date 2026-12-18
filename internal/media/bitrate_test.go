package media

import "testing"

// TestTrackBitRate 所有轨道都能读写推流端声明的码率，没声明时为 0。
func TestTrackBitRate(t *testing.T) {
	t.Parallel()
	aac, err := NewAACTrack([]byte{0x12, 0x08}, nil)
	if err != nil {
		t.Fatal(err)
	}
	g711, err := NewG711Track(CodecG711A, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range []BitRateTrack{
		NewH264Track(nil, nil, nil), NewH265Track(nil, nil, nil, nil), aac, g711, NewOpusTrack(nil),
	} {
		if tr.BitRate() != 0 {
			t.Fatalf("%s 默认码率应为 0，得到 %d", tr.Codec().Name(), tr.BitRate())
		}
		tr.SetBitRate(819200)
		if tr.BitRate() != 819200 {
			t.Fatalf("%s 设置后码率应为 819200，得到 %d", tr.Codec().Name(), tr.BitRate())
		}
	}
}
