package record

import (
	"errors"
	"fmt"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// MP4 里的对象类型编号（ISO 14496-1 的 objectTypeIndication，G711 用官方 libmov 自定义的值）。
const (
	objectH264  = 0x21
	objectH265  = 0x23
	objectAAC   = 0x40
	objectMP3   = 0x69
	objectMP1A  = 0x6B
	objectOpus  = 0xAD
	objectG711A = 0xFD
	objectG711U = 0xFE

	// streamTypeVisual、streamTypeAudio 是 esds 里的 streamType。
	streamTypeVisual = 0x04
	streamTypeAudio  = 0x05

	// mp3MaxMPEG2Rate 是 MP3 采样率超过它就改用 MPEG-1 的对象类型。
	mp3MaxMPEG2Rate = 24000
	// maxSampleRateField 是样本描述里采样率字段（16.16 定点数的整数部分）能放的上限，超过写 0。
	maxSampleRateField = 56635
	// opusHeadLen 是 OpusHead 里 dOps 之前的固定部分长度；extra 不够长就不写 dOps。
	opusHeadLen = 18
)

// ErrUnsupportedCodec 表示这种编码不能写进 MP4 文件。
var ErrUnsupportedCodec = errors.New("该编码不能写入 MP4")

// codecInfo 是一种编码在 MP4 里的对象类型、样本描述四字符码，和是不是视频。
type codecInfo struct {
	object byte
	tag    string
	video  bool
}

// codecInfoFor 返回编码对应的 MP4 描述。当前能写入 H264、H265、AAC、G711、Opus、MP3；
// 官方版还能写 H266、VP8、VP9、AV1、JPEG、MP2V、MP2A（上游 getMovIdByCodec 的对照表），这几种返回 ErrUnsupportedCodec，
// 差异登记在 docs/deviations.md，补齐由 ZLM-93 负责。MP3 采样率高于 24000 时按 MPEG-1 处理，和官方一致。
func codecInfoFor(codec media.CodecID, sampleRate int) (codecInfo, error) {
	switch codec {
	case media.CodecH264:
		return codecInfo{objectH264, "avc1", true}, nil
	case media.CodecH265:
		return codecInfo{objectH265, "hvc1", true}, nil
	case media.CodecAAC:
		return codecInfo{objectAAC, "mp4a", false}, nil
	case media.CodecG711A:
		return codecInfo{objectG711A, "alaw", false}, nil
	case media.CodecG711U:
		return codecInfo{objectG711U, "ulaw", false}, nil
	case media.CodecOpus:
		return codecInfo{objectOpus, "Opus", false}, nil
	case media.CodecMP3:
		if sampleRate > mp3MaxMPEG2Rate {
			return codecInfo{objectMP1A, "mp4a", false}, nil
		}
		return codecInfo{objectMP3, "mp4a", false}, nil
	default:
		return codecInfo{}, fmt.Errorf("%w: %s", ErrUnsupportedCodec, codec.Name())
	}
}

// writeVideoEntry 写视频样本描述（avc1、hvc1）：固定头部加 avcC 或 hvcC。
func writeVideoEntry(b *boxBuf, t *mp4Track) {
	start := b.begin(t.info.tag)
	b.zero(6)
	b.u16(1) // data_reference_index
	b.zero(16)
	b.u16(uint16(t.cfg.Width))
	b.u16(uint16(t.cfg.Height))
	b.u32(0x00480000) // 水平分辨率 72dpi
	b.u32(0x00480000) // 垂直分辨率 72dpi
	b.u32(0)
	b.u16(1)   // frame_count
	b.zero(32) // compressorname
	b.u16(0x18)
	b.u16(0xFFFF)
	switch t.info.object {
	case objectH264:
		writeConfigBox(b, "avcC", t.cfg.Extra)
	case objectH265:
		writeConfigBox(b, "hvcC", t.cfg.Extra)
	}
	b.end(start)
}

// writeConfigBox 写只含一段原样配置数据的盒子（avcC、hvcC）。
func writeConfigBox(b *boxBuf, typ string, extra []byte) {
	start := b.begin(typ)
	b.raw(extra)
	b.end(start)
}

// writeAudioEntry 写音频样本描述：固定头部，AAC、MP3 带 esds，Opus 带 dOps，G711 没有子盒子。
func writeAudioEntry(b *boxBuf, t *mp4Track) {
	start := b.begin(t.info.tag)
	b.zero(6)
	b.u16(1) // data_reference_index
	b.zero(8)
	b.u16(uint16(t.cfg.Channels))
	b.u16(uint16(t.cfg.SampleBits))
	b.u32(0)
	rate := t.cfg.SampleRate
	if rate > maxSampleRateField {
		rate = 0
	}
	b.u32(uint32(rate) << 16)
	switch t.info.object {
	case objectAAC, objectMP3, objectMP1A:
		writeESDS(b, t)
	case objectOpus:
		writeDOps(b, t.cfg.Extra)
	}
	b.end(start)
}

// writeDescriptorHeader 写 MPEG-4 描述符的头：标签加 4 字节的变长长度（固定占满 4 字节）。
func writeDescriptorHeader(b *boxBuf, tag byte, length int) {
	b.u8(tag)
	b.u8(byte(0x80 | length>>21))
	b.u8(byte(0x80 | length>>14))
	b.u8(byte(0x80 | length>>7))
	b.u8(byte(0x7F & length))
}

// ESDS 里各描述符的标签。
const (
	esDescrTag        = 0x03
	decoderConfigTag  = 0x04
	decoderSpecificTg = 0x05
	slConfigTag       = 0x06

	// esDefaultBitrate 是 esds 里最大码率和平均码率的固定值，官方 libmov 就是写这个数。
	esDefaultBitrate = 88360
)

// writeESDS 写 esds 盒子：ES 描述符里套解码器配置描述符（含 AudioSpecificConfig）和 SL 配置描述符。
func writeESDS(b *boxBuf, t *mp4Track) {
	start := b.beginFull("esds", 0, 0)
	extra := t.cfg.Extra
	decoderLen := 13
	if len(extra) > 0 {
		decoderLen += len(extra) + 5
	}
	writeDescriptorHeader(b, esDescrTag, 3+5+decoderLen+5+1)
	b.u16(uint16(t.id)) // ES_ID
	b.u8(0)
	writeDescriptorHeader(b, decoderConfigTag, decoderLen)
	b.u8(t.info.object)
	b.u8(0x01 | streamTypeAudio<<2)
	b.u24(0) // bufferSizeDB
	b.u32(esDefaultBitrate)
	b.u32(esDefaultBitrate)
	if len(extra) > 0 {
		writeDescriptorHeader(b, decoderSpecificTg, len(extra))
		b.raw(extra)
	}
	writeDescriptorHeader(b, slConfigTag, 1)
	b.u8(0x02)
	b.end(start)
}

// writeDOps 把 OpusHead 改写成 dOps 盒子；extra 不足 18 字节时什么都不写，和官方一致。
func writeDOps(b *boxBuf, extra []byte) {
	if len(extra) < opusHeadLen {
		return
	}
	b.u32(uint32(len(extra)))
	b.str("dOps")
	b.u8(0)
	b.u8(extra[9])
	b.u16(uint16(extra[11])<<8 | uint16(extra[10]))
	// 官方 libmov 在这里把 4 个字节错误地或在一起，保持原样（对外可见的文件内容）。
	b.u32(uint32(extra[15])<<8 | uint32(extra[14])<<8 | uint32(extra[13])<<8 | uint32(extra[12]))
	b.u16(uint16(extra[17])<<8 | uint16(extra[16]))
	b.raw(extra[opusHeadLen:])
}
