package hls

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestSharedRTMPNALAnnexBMerger 验证共享的RTMP长度前缀NAL在HLS合帧时恢复正确的Annex-B字节。
func TestSharedRTMPNALAnnexBMerger(t *testing.T) {
	for _, multi := range []bool{false, true} {
		raw := []byte{0, 0, 0, 3, 0x65, 0x80, 0x42}
		original := bytes.Clone(raw)
		f := media.NewLengthPrefixedNAL(media.CodecH264, 100, 120, raw)
		var m frameMerger
		if got := m.input(f); got != nil {
			t.Fatal("首帧不应立即刷出")
		}
		want := []byte{0, 0, 0, 1, 0x65, 0x80, 0x42}
		if multi {
			// 同时间戳、不可独立解码的后续NAL保持原有合帧顺序。
			part := []byte{0, 0, 0, 2, 0x41, 0x00}
			if got := m.input(media.NewLengthPrefixedNAL(media.CodecH264, 100, 120, part)); got != nil {
				t.Fatal("同时间戳的后续NAL不应刷出")
			}
			want = append(want, 0, 0, 0, 1, 0x41, 0x00)
		}
		got := m.flush()
		if got == nil || !bytes.Equal(got.data, want) || !got.key || got.dts != 100 || got.pts != 120 || !bytes.Equal(raw, original) {
			t.Fatalf("合帧改变码流/关键帧/时间戳，got=%+v", got)
		}
	}
}
