package rtmpmedia

import (
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// h265Decoder 把传统或 Enhanced H.265 RTMP 包解成帧。
type h265Decoder struct {
	track    *media.H265Track
	emit     func(media.Frame) error
	info     videoPacketInfo
	hasInfo  bool
	enhanced bool
}

// newH265Decoder 创建 H.265 RTMP 解包器（传统与 Enhanced）。
func newH265Decoder(emit func(media.Frame) error, now func() time.Time) *h265Decoder {
	return &h265Decoder{track: media.NewH265Track(nil, nil, nil, now), emit: emit}
}

// Track 返回关联轨道。
func (d *h265Decoder) Track() media.Track { return d.track }

// Input 处理视频 RTMP 包。
func (d *h265Decoder) Input(pkt *rtmp.Packet) error {
	p := pkt.Payload
	info := parseVideoPayload(p)
	if info.codec == media.CodecH265 {
		d.info, d.hasInfo, d.enhanced = info, true, info.enhanced
	}
	if !d.hasInfo {
		info = parseVideoPayload(p)
	}
	if info.enhanced {
		if info.codec != media.CodecH265 {
			return errBadPacket
		}
		return d.inputEnhanced(pkt, info)
	}
	if isConfigPayload(rtmp.TypeVideo, p) {
		if len(p) <= 5 {
			return nil
		}
		extra := p[5:]
		d.track.SetExtraData(extra)
		d.emitHVCCConfig(extra)
		return nil
	}
	if len(p) <= 9 {
		return nil
	}
	cts := readCTS24(p[2:5])
	pts := uint64(max(0, int64(pkt.Timestamp)+int64(cts)))
	return d.emitNALUs(p[5:], uint64(pkt.Timestamp), pts)
}

// inputEnhanced 解析 Enhanced RTMP H.265 视频包。
func (d *h265Decoder) inputEnhanced(pkt *rtmp.Packet, info videoPacketInfo) error {
	p := pkt.Payload
	switch info.pktType {
	case rtmpPktSeqStart:
		if len(p) <= enhancedHeaderSize {
			return nil
		}
		extra := p[enhancedHeaderSize:]
		d.track.SetExtraData(extra)
		d.emitHVCCConfig(extra)
		return nil
	case rtmpPktCoded, rtmpPktCodedNoCTS:
		data := p[enhancedHeaderSize:]
		pts := uint64(pkt.Timestamp)
		if info.pktType == rtmpPktCoded {
			if len(data) < 3 {
				return nil
			}
			cts := readCTS24(data)
			pts = uint64(max(0, int64(pkt.Timestamp)+int64(cts)))
			data = data[3:]
		}
		if len(data) < 4 {
			return nil
		}
		return d.emitNALUs(data, uint64(pkt.Timestamp), pts)
	case 2: // seq end：仅含头、无体的包会让官方推流中断（见金样 header_only_packet）
		if len(p) <= enhancedHeaderSize {
			return errBadPacket
		}
		return nil
	default:
		return nil
	}
}

// emitNALUs 把长度前缀 NAL 列表解成带起始码的帧并交给轨道。
func (d *h265Decoder) emitNALUs(data []byte, dts, pts uint64) error {
	splitNALUSize(data, func(nal []byte) {
		if len(nal) == 0 {
			return
		}
		buf := append([]byte{0, 0, 0, 1}, nal...)
		fr := media.Frame{Codec: media.CodecH265, DTS: dts, PTS: pts, Data: buf, Prefix: 4}
		out, err := d.track.Input(fr)
		if err != nil {
			return
		}
		for _, f := range out {
			if err := d.emit(f); err != nil {
				return
			}
		}
	})
	return nil
}

// emitHVCCConfig 把 hvcC 里的 VPS/SPS/PPS 按时间戳 0 喂给轨道，对齐官方 setExtraData 行为。
func (d *h265Decoder) emitHVCCConfig(extra []byte) {
	vps, sps, pps := media.ParseHVCC(extra)
	for _, ps := range [][]byte{vps, sps, pps} {
		if len(ps) > 0 {
			buf := append([]byte{0, 0, 0, 1}, ps...)
			fr := media.Frame{Codec: media.CodecH265, DTS: 0, PTS: 0, Data: buf, Prefix: 4}
			if out, err := d.track.Input(fr); err == nil {
				for _, f := range out {
					if err := d.emit(f); err != nil {
						return
					}
				}
			}
		}
	}
}

// h265Encoder 封装 H.265 为 RTMP 视频包（传统或 Enhanced）。
type h265Encoder struct {
	track    *media.H265Track
	merger   nalMerger
	enhanced bool
	out      func(*rtmp.Packet)
	sentCfg  bool
}

// newH265Encoder 创建 H.265 RTMP 封包器。
func newH265Encoder(t *media.H265Track, enhanced bool, out func(*rtmp.Packet)) *h265Encoder {
	return &h265Encoder{track: t, enhanced: enhanced, out: out}
}

// Track 返回编码轨道。
func (e *h265Encoder) Track() media.Track { return e.track }

// MakeConfig 输出序列头。
func (e *h265Encoder) MakeConfig() {
	if e.sentCfg {
		return
	}
	extra := e.track.ExtraData()
	if len(extra) == 0 {
		return
	}
	var payload []byte
	if e.enhanced {
		payload = appendFourCC([]byte{0x90 | rtmpPktSeqStart}, fourccHEVC)
		payload = append(payload, extra...)
	} else {
		head := byte(rtmpCodecH265 | (rtmpFrameTypeKey << 4))
		payload = append([]byte{head, rtmpH264ConfigHdr, 0, 0, 0}, extra...)
	}
	e.out(rtmp.NewForwardedPacket(rtmp.TypeVideo, payload, 0))
	e.sentCfg = true
}

// RemakeConfig 在配置更新时重新发 H.265 序列头。
func (e *h265Encoder) RemakeConfig() {
	e.sentCfg = false
	e.MakeConfig()
}

// Input 编码一帧。
func (e *h265Encoder) Input(f media.Frame) error {
	e.merger.input(&f, func(dts, pts uint64, payload []byte, key bool) {
		ft := 2
		if key {
			ft = rtmpFrameTypeKey
		}
		var body []byte
		cts := int32(int64(pts) - int64(dts))
		if e.enhanced {
			body = appendFourCC([]byte{byte(0x80 | (ft << 4) | rtmpPktCoded)}, fourccHEVC)
			body = append(body, writeCTS24(cts)...)
			body = append(body, payload...)
		} else {
			head := byte(rtmpCodecH265 | (byte(ft) << 4))
			body = append([]byte{head, rtmpH264NALU}, writeCTS24(cts)...)
			body = append(body, payload...)
		}
		e.out(rtmp.NewForwardedPacket(rtmp.TypeVideo, body, uint32(dts)))
	})
	return nil
}

// Flush 刷出合并缓存。
func (e *h265Encoder) Flush() {
	e.merger.input(nil, func(dts, pts uint64, payload []byte, key bool) {
		ft := 2
		if key {
			ft = rtmpFrameTypeKey
		}
		var body []byte
		cts := int32(int64(pts) - int64(dts))
		if e.enhanced {
			body = appendFourCC([]byte{byte(0x80 | (ft << 4) | rtmpPktCoded)}, fourccHEVC)
			body = append(body, writeCTS24(cts)...)
			body = append(body, payload...)
		} else {
			head := byte(rtmpCodecH265 | (byte(ft) << 4))
			body = append([]byte{head, rtmpH264NALU}, writeCTS24(cts)...)
			body = append(body, payload...)
		}
		e.out(rtmp.NewForwardedPacket(rtmp.TypeVideo, body, uint32(dts)))
	})
}
