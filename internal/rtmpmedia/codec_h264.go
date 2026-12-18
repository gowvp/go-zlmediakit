package rtmpmedia

import (
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// h264Decoder 把传统 H.264 RTMP 包解成带起始码的帧。
type h264Decoder struct {
	track *media.H264Track
	emit  func(media.Frame) error
}

// newH264Decoder 创建传统 H.264 RTMP 解包器。
func newH264Decoder(emit func(media.Frame) error, now func() time.Time) *h264Decoder {
	return &h264Decoder{track: media.NewH264Track(nil, nil, now), emit: emit}
}

// Track 返回关联的轨道，供解复用登记。
func (d *h264Decoder) Track() media.Track { return d.track }

// Input 处理一条视频 RTMP 包。
// 允许超长：需要分流处理序列头参数集解包与带时间戳视频 NALU 切帧输出。
func (d *h264Decoder) Input(pkt *rtmp.Packet) error {
	p := pkt.Payload
	if isConfigPayload(rtmp.TypeVideo, p) {
		if len(p) <= 5 {
			return nil
		}
		d.track.LoadAVCC(p[5:])
		sps, pps := media.ParseAVCC(p[5:])
		for _, ps := range [][]byte{sps, pps} {
			if len(ps) > 0 {
				data := append([]byte{0, 0, 0, 1}, ps...)
				fr := media.Frame{Codec: media.CodecH264, DTS: 0, PTS: 0, Data: data, Prefix: 4}
				if out, err := d.track.Input(fr); err == nil {
					for _, f := range out {
						if err := d.emit(f); err != nil {
							return err
						}
					}
				}
			}
		}
		return nil
	}
	if len(p) <= 9 {
		return nil
	}
	cts := readCTS24(p[2:5])
	pts := uint64(max(0, int64(pkt.Timestamp)+int64(cts)))
	dts := uint64(pkt.Timestamp)
	splitNALUSize(p[5:], func(nal []byte) {
		if len(nal) == 0 {
			return
		}
		data := append([]byte{0, 0, 0, 1}, nal...)
		fr := media.Frame{Codec: media.CodecH264, DTS: dts, PTS: pts, Data: data, Prefix: 4}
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

// h264Encoder 把 H.264 帧封装成传统 RTMP 视频包。
type h264Encoder struct {
	track    *media.H264Track
	merger   nalMerger
	enhanced bool
	out      func(*rtmp.Packet)
	sentCfg  bool
}

// newH264Encoder 创建 H.264 RTMP 封包器。
func newH264Encoder(t *media.H264Track, enhanced bool, out func(*rtmp.Packet)) *h264Encoder {
	return &h264Encoder{track: t, enhanced: enhanced, out: out}
}

// Track 返回编码轨道。
func (e *h264Encoder) Track() media.Track { return e.track }

// MakeConfig 生成并输出 H.264 序列头包（尚未发送时）；Enhanced 走 avc1 四字节头。
func (e *h264Encoder) MakeConfig() {
	if e.sentCfg {
		return
	}
	extra := e.track.ExtraData()
	if len(extra) == 0 {
		return
	}
	var payload []byte
	if e.enhanced {
		payload = appendFourCC([]byte{byte(0x90 | rtmpPktSeqStart)}, 0x61766331)
		payload = append(payload, extra...)
	} else {
		head := byte(rtmpCodecH264 | (rtmpFrameTypeKey << 4))
		payload = append([]byte{head, rtmpH264ConfigHdr, 0, 0, 0}, extra...)
	}
	e.out(rtmp.NewForwardedPacket(rtmp.TypeVideo, payload, 0))
	e.sentCfg = true
}

// RemakeConfig 在配置更新时重新发 H.264 序列头。
func (e *h264Encoder) RemakeConfig() {
	e.sentCfg = false
	e.MakeConfig()
}

// Input 编码一帧。
func (e *h264Encoder) Input(f media.Frame) error {
	e.merger.input(&f, e.emitMerged)
	return nil
}

// Flush 刷出合并中的视频。
func (e *h264Encoder) Flush() {
	e.merger.input(nil, e.emitMerged)
}

// emitMerged 把合并后的 NAL 负载封成传统或 Enhanced H.264 RTMP 视频包。
func (e *h264Encoder) emitMerged(dts, pts uint64, payload []byte, key bool) {
	ft := 2
	if key {
		ft = rtmpFrameTypeKey
	}
	var body []byte
	if e.enhanced {
		body = appendFourCC([]byte{byte(0x80 | (ft << 4) | rtmpPktCoded)}, 0x61766331)
		body = append(body, writeCTS24(int32(int64(pts)-int64(dts)))...)
		body = append(body, payload...)
	} else {
		head := byte(rtmpCodecH264 | (byte(ft) << 4))
		body = append([]byte{head, rtmpH264NALU}, writeCTS24(int32(int64(pts)-int64(dts)))...)
		body = append(body, payload...)
	}
	e.out(rtmp.NewForwardedPacket(rtmp.TypeVideo, body, uint32(dts)))
}
