package record

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestMP2VClock 直接走录制入口，验证 90kHz 时钟回绕和不同编码顺序，不能靠时间戳回退猜测 B 帧。
func TestMP2VClock(t *testing.T) {
	for _, tc := range []struct {
		name     string
		pictures []byte
		ticks    []uint32
		want     []int64
		dts      []int64
	}{
		{"twoB", []byte{1, 2, 3, 3}, []uint32{0, 18000, 6000, 12000}, []int64{0, 200, 67, 133}, []int64{0, 67, 133, 200}},
		{"oneBWrap", []byte{1, 2, 3}, []uint32{0xfffff000, 7904, 1904}, []int64{0, 133, 67}, []int64{0, 67, 133}},
		{"noBRewind", []byte{1, 2, 2}, []uint32{0, 12000, 6000}, []int64{0, 66, 132}, []int64{0, 66, 132}},
		{"repeated", []byte{1, 2, 3}, []uint32{0, 6000, 6000}, []int64{0, 66, 132}, []int64{0, 66, 132}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			track := mp2vClockTrack(t, tc.pictures, tc.ticks)
			for i, s := range track.samples {
				if s.pts != tc.want[i] || s.dts != tc.dts[i] {
					t.Fatalf("第 %d 帧时钟 DTS=%d PTS=%d，预期显示时间 %d", i, s.dts, s.pts, tc.want[i])
				}
				if i > 0 && s.dts <= track.samples[i-1].dts {
					t.Fatalf("第 %d 帧 DTS 不递增", i)
				}
			}
		})
	}
}

// mp2vClockTrack 给每帧一个固定的输入时钟，检查只有合法重排才能覆盖它。
func mp2vClockTrack(t *testing.T, pictures []byte, ticks []uint32) *mp4Track {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "clock.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}()
	mux, err := NewMP4Muxer(f, false)
	if err != nil {
		t.Fatal(err)
	}
	tr := newExtraCodecTrack(t, media.CodecMP2V)
	if _, err := tr.Input(loadMP2VFramesForRecord(t)[0]); err != nil {
		t.Fatal(err)
	}
	if err := mux.AddTrack(tr); err != nil {
		t.Fatal(err)
	}
	for i, p := range pictures {
		frame := media.Frame{Codec: media.CodecMP2V, DTS: uint64(100 + i*66), Data: []byte{0, 0, 1, 0, 0, p << 3}, HasMP2VStamp: true, MP2VStamp: ticks[i]}
		if ok, err := mux.InputFrame(frame); err != nil || !ok {
			t.Fatalf("写帧失败 %v %v", ok, err)
		}
	}
	if err := mux.Close(); err != nil {
		t.Fatal(err)
	}
	return mux.w.(*MP4Writer).tracks[0]
}
