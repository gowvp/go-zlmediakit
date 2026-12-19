package rtpsender

import (
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
)

// mpegIDByCodec 把媒体编码映射到 PS 流类型；不支持时返回 -1。
func mpegIDByCodec(c media.CodecID) int {
	switch c {
	case media.CodecH264:
		return mpegps.StreamH264
	case media.CodecH265:
		return mpegps.StreamH265
	case media.CodecAAC:
		return mpegps.StreamAAC
	case media.CodecG711A:
		return mpegps.StreamG711A
	case media.CodecG711U:
		return mpegps.StreamG711U
	case media.CodecOpus:
		return mpegps.StreamOpus
	default:
		return -1
	}
}
