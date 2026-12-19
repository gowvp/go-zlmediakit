package rtpsender

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestMpegIDByCodec 常用编码应能映射到 PS 流类型。
func TestMpegIDByCodec(t *testing.T) {
	cases := []media.CodecID{media.CodecH264, media.CodecH265, media.CodecAAC, media.CodecG711A, media.CodecG711U, media.CodecOpus}
	for _, c := range cases {
		if mpegIDByCodec(c) < 0 {
			t.Fatalf("应支持 %v", c)
		}
	}
	if mpegIDByCodec(media.CodecID(255)) >= 0 {
		t.Fatal("未知应 -1")
	}
}
