package rtmpmedia

import (
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// vpxTrack 共享 AV1、VP8 和 VP9 的配置接口，这三种编码在 RTMP 上的时间布局完全一样。
type vpxTrack interface {
	media.Track
	SetExtraData([]byte)
	ExtraData() []byte
	FrameRate() float64
}

// vpxCodecs 返回传统编码号和增强头 FourCC，元数据和媒体包都用这张对应表。
func vpxCodecs(id media.CodecID) (byte, uint32) {
	switch id {
	case media.CodecVP8:
		return rtmpCodecVP8, fourccVP8
	case media.CodecVP9:
		return rtmpCodecVP9, fourccVP9
	default:
		return rtmpCodecAV1, fourccAV1
	}
}

// vpxDecoder 从首包确定布局，避免增强推流中途改用传统头破坏后续帧。
type vpxDecoder struct {
	track                 vpxTrack
	emit                  func(media.Frame) error
	initialized, enhanced bool
}

// Track 返回同一条轨道，确保配置和媒体帧更新后查询能看到真实参数。
func (d *vpxDecoder) Track() media.Track { return d.track }

// Input 接受 CodedFrames 和旧版 CodedFramesX。增强头后都是载荷，只有传统头带有符号的 CTS。
func (d *vpxDecoder) Input(pkt *rtmp.Packet) error {
	p := pkt.PayloadBytes()
	if err := checkFirstVideoPacket(p); err != nil {
		return err
	}
	info := parseVideoPayload(p)
	if !d.initialized {
		d.initialized, d.enhanced = true, info.enhanced
	}
	if d.enhanced && (!info.enhanced || info.codec != d.track.Codec()) {
		return errBadPacket
	}
	if len(p) <= enhancedHeaderSize {
		return nil
	}
	data := p[enhancedHeaderSize:]
	if (d.enhanced && info.pktType == rtmpPktSeqStart) || (!d.enhanced && pkt.IsConfigFrame()) {
		d.track.SetExtraData(data)
		return nil
	}
	pts := pkt.Timestamp
	if !d.enhanced {
		pts += uint32(readCTS24(p[2:5]))
	} else if info.pktType != rtmpPktCoded && info.pktType != rtmpPktCodedNoCTS {
		return nil
	}
	frames, err := d.track.Input(media.Frame{Codec: d.track.Codec(), DTS: uint64(pkt.Timestamp), PTS: uint64(pts), Data: data})
	if err != nil {
		return err
	}
	for _, f := range frames {
		if err := d.emit(f); err != nil {
			return err
		}
	}
	return nil
}

// vpxEncoder 每帧封一个包，不需要合并 NAL。
type vpxEncoder struct {
	track      vpxTrack
	enhanced   bool
	out        func(*rtmp.Packet)
	sentConfig bool
}

// Track 让复用器可以读取已学习的轨道参数。
func (e *vpxEncoder) Track() media.Track { return e.track }

// MakeConfig 允许第一帧提供配置，未就绪时不提前发布空参数。
func (e *vpxEncoder) MakeConfig() {
	if !e.track.Ready() {
		return
	}
	data := e.track.ExtraData()
	if len(data) == 0 {
		return
	}
	head := e.header(true, rtmpPktSeqStart, 0)
	e.out(rtmp.NewForwardedPacket(rtmp.TypeVideo, append(head, data...), 0))
	e.sentConfig = true
}

// RemakeConfig 收到新的序列头时刷新播放端缓存。
func (e *vpxEncoder) RemakeConfig() { e.MakeConfig() }

// Flush 单帧直接发送，无需清空缓存。
func (e *vpxEncoder) Flush() {}

// header 生成 5 字节的帧头，传统头末尾三个字节保留有符号的显示时间差。
func (e *vpxEncoder) header(key bool, kind byte, cts int32) []byte {
	codec, fourcc := vpxCodecs(e.track.Codec())
	flags := byte(0x20)
	if key {
		flags = rtmpFrameTypeKey << 4
	}
	if e.enhanced {
		return appendFourCC([]byte{0x80 | flags | kind}, fourcc)
	}
	return append([]byte{flags | codec, kind}, writeCTS24(cts)...)
}

// Input 增强包把显示时间写入时间戳，传统包保留解码时间和时间差。
func (e *vpxEncoder) Input(f media.Frame) error {
	if !e.sentConfig {
		e.MakeConfig()
	}
	pts := framePTS(f)
	ts := f.DTS
	if e.enhanced {
		ts = pts
	}
	head := e.header(f.IsKey(), rtmpPktCoded, int32(pts-f.DTS))
	e.out(rtmp.NewForwardedPacket(rtmp.TypeVideo, append(head, f.Payload()...), uint32(ts)))
	return nil
}
