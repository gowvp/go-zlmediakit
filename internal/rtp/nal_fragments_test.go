package rtp

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

type videoInput interface {
	Input(*Packet) ([]media.Frame, bool)
}

// compareOwnedFrames 逐包比较原解包和独占分片解包的字节、时间戳及GOP标记。
func compareOwnedFrames(t *testing.T, old, new videoInput, packets []*Packet) {
	t.Helper()
	for i, p := range packets {
		a, ak := old.Input(p)
		b, bk := new.Input(p)
		if ak != bk || len(a) != len(b) {
			t.Fatalf("packet %d: frames or GOP start differ", i)
		}
		for j, f := range a {
			g := b[j]
			if f.IsKey() != g.IsKey() || f.IsConfig() != g.IsConfig() || f.IsDroppable() != g.IsDroppable() || f.Decodable() != g.Decodable() || f.PTS != g.PTS || f.DTS != g.DTS || f.Codec != g.Codec || f.Size() != g.Size() || !bytes.Equal(f.AnnexBData(), g.AnnexBData()) {
				t.Fatalf("packet %d frame %d differs", i, j)
			}
		}
	}
}

// TestOwnedFragmentsGolden 用原H264/H265金样核对分片行为与旧路径一致。
func TestOwnedFragmentsGolden(t *testing.T) {
	files, err := os.ReadDir(depGoldenDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f.Name()), ".json")
		switch {
		case strings.HasPrefix(name, "h264"):
			t.Run(name, func(t *testing.T) {
				compareOwnedFrames(t, NewH264Decoder(), NewOwnedH264Decoder(), loadDepGolden(t, name).inputPackets(t, 90000))
			})
		case strings.HasPrefix(name, "h265"):
			t.Run(name, func(t *testing.T) {
				compareOwnedFrames(t, NewH265Decoder(), NewOwnedH265Decoder(), loadDepGolden(t, name).inputPackets(t, 90000))
			})
		}
	}
}

// TestOwnedFragmentsRealSized 用真实尺寸的FU片段和缺包验证共享分片重组及关键帧恢复。
func TestOwnedFragmentsRealSized(t *testing.T) {
	for _, codec := range []media.CodecID{media.CodecH264, media.CodecH265} {
		t.Run(fmt.Sprint(codec), func(t *testing.T) {
			var old, new videoInput
			var start, mid, end []byte
			if codec == media.CodecH264 {
				old, new = NewH264Decoder(), NewOwnedH264Decoder()
				start = []byte{0x7c, 0x85}
				mid = []byte{0x7c, 0x05}
				end = []byte{0x7c, 0x45}
			} else {
				old, new = NewH265Decoder(), NewOwnedH265Decoder()
				start = []byte{0x62, 1, 0x93}
				mid = []byte{0x62, 1, 0x13}
				end = []byte{0x62, 1, 0x53}
			}
			g := depGolden{}
			for i, frag := range [][]byte{start, mid, end, start, end, start, mid, end} {
				seq := uint16(i + 1)
				if i >= 4 {
					seq++
				} // 中间缺失，后续IDR恢复。
				payload := append(bytes.Clone(frag), bytes.Repeat([]byte{0x80}, 1200)...)
				g.Input = append(g.Input, struct {
					Seq     uint16 `json:"seq"`
					TS      uint32 `json:"ts"`
					Marker  bool   `json:"marker"`
					Payload string `json:"payload"`
				}{Seq: seq, TS: uint32(i/3+1) * 9000, Payload: hex.EncodeToString(payload)})
			}
			compareOwnedFrames(t, old, new, g.inputPackets(t, 90000))
		})
	}
}
