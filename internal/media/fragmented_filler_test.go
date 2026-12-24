package media

import (
	"bytes"
	"sync"
	"testing"
)

// TestCompactH264FillerExact 仅压缩标准重复填充，保持全部NAL字节、时间戳和下游轨道语义。
func TestCompactH264FillerExact(t *testing.T) {
	nal := append([]byte{0x0c}, bytes.Repeat([]byte{0xff}, 2047)...)
	nal = append(nal, 0x80)
	f, ok := CompactH264Filler(123, nal)
	if !ok || f.fragmented.parts != nil || f.fragmented.data != nil || f.Size() != len(nal)+4 || f.IsKey() || f.IsConfig() || f.IsDroppable() {
		t.Fatal("filler retained backing or changed classification")
	}
	track := NewH264Track(nil, nil, nil)
	out, err := track.Input(f)
	if err != nil || len(out) != 1 || out[0].fragmented != f.fragmented || f.fragmented.data != nil {
		t.Fatal("track materialized filler early")
	}
	want := append([]byte{0, 0, 0, 1}, nal...)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if !bytes.Equal(f.AnnexBData(), want) || !bytes.Equal(f.Payload(), nal) {
				t.Error("filler bytes changed")
			}
		})
	}
	wg.Wait()
	for _, idx := range []int{1, 311, len(nal) - 1} {
		bad := bytes.Clone(nal)
		bad[idx] = 0x00
		if _, ok := CompactH264Filler(0, bad); ok {
			t.Fatal("nonstandard filler compressed")
		}
	}
	frags := [][]byte{nal[1:800], nal[800:1400], nal[1400:]}
	lazy := NewFragmentedNAL(CodecH264, 123, [2]byte{nal[0]}, 1, frags, len(nal))
	if !lazy.fragmented.fillerRun || lazy.fragmented.parts != nil || !bytes.Equal(lazy.AnnexBData(), want) {
		t.Fatal("fragmented filler not lossless")
	}
}
