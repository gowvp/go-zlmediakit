package rtmpmedia

import (
	"encoding/binary"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// RTMP 首字节里的编码号与包类型，数值与官方 Rtmp.h 一致。
const (
	rtmpCodecH264      = 7
	rtmpCodecH265      = 12
	rtmpCodecAV1       = 13
	rtmpCodecVP8       = 14
	rtmpCodecVP9       = 15
	rtmpCodecMP3       = 2
	rtmpCodecAAC       = 10
	rtmpCodecExAudio   = 9
	rtmpCodecG711A     = 7
	rtmpCodecG711U     = 8
	rtmpCodecOpus      = 13
	rtmpFrameTypeKey   = 1
	rtmpPktSeqStart    = 0
	rtmpPktCoded       = 1
	rtmpPktCodedNoCTS  = 3
	rtmpAACConfigHdr   = 0
	rtmpAACRaw         = 1
	rtmpH264ConfigHdr  = 0
	rtmpH264NALU       = 1
	enhancedHeaderSize = 5
	fourccVP8          = 0x76703038 // "vp08"
	fourccVP9          = 0x76703039 // "vp09"
	fourccMP3          = 0x2e6d7033 // ".mp3"
	fourccAV1          = 0x61763031 // "av01"
	fourccHEVC         = 0x68766331 // "hvc1"
	fourccOpus         = 0x4F707573 // "Opus"
)

// rtmpAudioCodecID 从音频包首字节读出编码号；空包返回 0，不会越界。
func rtmpAudioCodecID(p []byte) int {
	if len(p) < 1 {
		return 0
	}
	return int(p[0] >> 4)
}

// rtmpVideoCodecID 从传统视频包读出编码号；扩展头或空包返回 0。
func rtmpVideoCodecID(p []byte) int {
	if len(p) < 1 || p[0]>>7 != 0 {
		return 0
	}
	return int(p[0] & 0x0f)
}

// rtmpAudioSampleRate 从 FLV 音频头读出采样率；空包返回 0。
func rtmpAudioSampleRate(p []byte) int {
	if len(p) < 1 {
		return 0
	}
	idx := (p[0] & 0x0C) >> 2
	rates := []int{5512, 11025, 22050, 44100}
	if idx >= uint8(len(rates)) {
		return 0
	}
	return rates[idx]
}

// rtmpAudioSampleBit 从 FLV 音频头读出采样位深；空包返回 0。
func rtmpAudioSampleBit(p []byte) int {
	if len(p) < 1 {
		return 0
	}
	if p[0]&0x02 != 0 {
		return 16
	}
	return 8
}

// rtmpAudioChannels 从 FLV 音频头读出声道数；空包返回 0。
func rtmpAudioChannels(p []byte) int {
	if len(p) < 1 {
		return 0
	}
	if p[0]&0x01 != 0 {
		return 2
	}
	return 1
}

// isVideoKeyPayload 判断视频负载首字节是否表示关键帧（含扩展头 3 位帧类型）。
func isVideoKeyPayload(p []byte) bool {
	if len(p) < 1 {
		return false
	}
	if p[0]>>7 != 0 {
		return (p[0]>>4)&0x07 == rtmpFrameTypeKey
	}
	return p[0]>>4 == rtmpFrameTypeKey
}

// isConfigPayload 判断负载是不是配置帧，规则与 internal/rtmp.Packet.IsConfigFrame 一致。
func isConfigPayload(typ uint8, p []byte) bool {
	switch typ {
	case rtmp.TypeAudio:
		if len(p) < 1 {
			return false
		}
		switch p[0] >> 4 {
		case rtmpCodecAAC:
			return len(p) >= 2 && p[1] == rtmpAACConfigHdr
		case rtmpCodecExAudio:
			return p[0]&0x0f == rtmpPktSeqStart
		}
	case rtmp.TypeVideo:
		if !isVideoKeyPayload(p) {
			return false
		}
		if p[0]>>7 != 0 {
			return p[0]&0x0f == rtmpPktSeqStart
		}
		if p[0]&0x0f != rtmpCodecH264 && p[0]&0x0f != rtmpCodecH265 {
			return false
		}
		return len(p) >= 2 && p[1] == rtmpH264ConfigHdr
	}
	return false
}

// videoPacketInfo 描述解析后的视频 RTMP 包信息。
type videoPacketInfo struct {
	codec     media.CodecID
	enhanced  bool
	pktType   int
	frameType int
}

// parseVideoPayload 解析视频包负载，得到编码与包类型；数据不足时 codec 为 CodecInvalid。
// 允许超长：首字节低四位在传统头里表示编码，在增强头里表示包类型。把两种头的字段位置和编码映射放在一起，方便核对解析规则。
func parseVideoPayload(p []byte) videoPacketInfo {
	var info videoPacketInfo
	info.codec = media.CodecInvalid
	if len(p) < 1 {
		return info
	}
	if p[0]>>7 != 0 {
		if len(p) < enhancedHeaderSize {
			return info
		}
		info.enhanced = true
		info.frameType = int((p[0] >> 4) & 0x07)
		info.pktType = int(p[0] & 0x0f)
		fourcc := binary.BigEndian.Uint32(p[1:5])
		switch fourcc {
		case fourccVP8:
			info.codec = media.CodecVP8
		case fourccVP9:
			info.codec = media.CodecVP9
		case fourccAV1:
			info.codec = media.CodecAV1
		case fourccHEVC:
			info.codec = media.CodecH265
		case 0x61766331: // avc1
			info.codec = media.CodecH264
		default:
			info.codec = media.CodecInvalid
		}
		return info
	}
	info.frameType = int(p[0] >> 4)
	switch p[0] & 0x0f {
	case rtmpCodecAV1:
		info.codec = media.CodecAV1
	case rtmpCodecVP8:
		info.codec = media.CodecVP8
	case rtmpCodecVP9:
		info.codec = media.CodecVP9
	case rtmpCodecH264:
		info.codec = media.CodecH264
	case rtmpCodecH265:
		info.codec = media.CodecH265
	}
	if len(p) >= 2 {
		info.pktType = int(p[1])
	}
	return info
}

// readCTS24 读取 3 字节大端补码合成时间偏移。
func readCTS24(b []byte) int32 {
	if len(b) < 3 {
		return 0
	}
	v := int32(b[0])<<16 | int32(b[1])<<8 | int32(b[2])
	const sign = int32(-8388608) // 0xFF800000 的 int32 值
	return (v + sign) ^ sign
}

// writeCTS24 把合成时间偏移写成 3 字节大端补码。
func writeCTS24(cts int32) []byte {
	return []byte{byte(cts >> 16), byte(cts >> 8), byte(cts)}
}

// appendFourCC 把 4 字节 FourCC 整数追加到 buf。
func appendFourCC(buf []byte, fourcc uint32) []byte {
	return append(buf, byte(fourcc>>24), byte(fourcc>>16), byte(fourcc>>8), byte(fourcc))
}

// appendNALUSize 把若干 NAL 按 MP4 长度前缀格式拼接。
func appendNALUSize(buf []byte, nals ...[]byte) []byte {
	for _, n := range nals {
		l := len(n)
		buf = append(buf, byte(l>>24), byte(l>>16), byte(l>>8), byte(l))
		buf = append(buf, n...)
	}
	return buf
}

// splitNALUSize 按 4 字节长度前缀拆分 NAL，回调保留前缀且限制单元切片容量；畸形数据静默停止。
func splitNALUSize(data []byte, fn func(unit []byte)) {
	for len(data) >= 4 {
		l := int(binary.BigEndian.Uint32(data))
		if l < 0 || l > len(data)-4 {
			return
		}
		end := l + 4
		fn(data[:end:end])
		data = data[end:]
	}
}

// rtmpNALFrame 避免直通 RTMP GOP 与跨协议 GOP 保存同一 NAL 的两份大载荷。
// 小切片不保留超过其两倍的底层消息分配，防止极大包中单个小 NAL 延长整个包的寿命。
func rtmpNALFrame(codec media.CodecID, dts, pts uint64, unit []byte, backingCap int) media.Frame {
	if len(unit) >= (backingCap+1)/2 {
		return media.NewLengthPrefixedNAL(codec, dts, pts, unit)
	}
	// 小NAL原本必须独立复制；标准重复填充可无损保存而不拖住大消息。
	if codec == media.CodecH264 && len(unit) >= 5 {
		if frame, ok := media.CompactH264Filler(pts, unit[4:]); ok {
			frame.DTS = dts
			return frame
		}
	}
	data := make([]byte, len(unit))
	data[3] = 1
	copy(data[4:], unit[4:])
	return media.Frame{Codec: codec, DTS: dts, PTS: pts, Data: data, Prefix: 4}
}
