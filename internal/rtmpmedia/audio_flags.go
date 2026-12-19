package rtmpmedia

import "github.com/gowvp/go-zlmediakit/internal/media"

// audioRtmpFlags 根据音频轨道生成 FLV/RTMP 音频首字节，与官方 getAudioRtmpFlags 一致。
func audioRtmpFlags(t media.Track) byte {
	info := t.Info()
	rate := info.SampleRate
	ch := info.Channels
	bit := info.SampleBit
	flvType := audioCodecType(t.Codec())
	if flvType == 0 {
		return 0
	}
	switch t.Codec() {
	case media.CodecAAC, media.CodecOpus:
		rate, bit, ch = 44100, 16, 2
	}
	var flvRate byte
	switch rate {
	case 44100:
		flvRate = 3
	case 22050:
		flvRate = 2
	case 11025:
		flvRate = 1
	case 8000, 16000, 5512:
		flvRate = 0
	default:
		return 0
	}
	stereo := byte(0)
	if ch > 1 {
		stereo = 1
	}
	sample16 := byte(0)
	if bit == 16 {
		sample16 = 1
	}
	return flvType<<4 | flvRate<<2 | sample16<<1 | stereo
}

// audioCodecType 返回 FLV 音频编码号（高 4 位）。
func audioCodecType(c media.CodecID) byte {
	switch c {
	case media.CodecMP3:
		return rtmpCodecMP3
	case media.CodecAAC:
		return rtmpCodecAAC
	case media.CodecG711A:
		return rtmpCodecG711A
	case media.CodecG711U:
		return rtmpCodecG711U
	case media.CodecOpus:
		return rtmpCodecOpus
	default:
		return 0
	}
}
