package rtmpmedia

import (
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// av1Decoder 为 Enhanced RTMP 直通流提取轨道信息，播放仍转发原始包。
type av1Decoder struct {
	track *media.AV1Track
	emit  func(media.Frame) error
}

// Track 返回同一条轨道，确保配置和媒体帧更新后查询能看到真实参数。
func (d *av1Decoder) Track() media.Track { return d.track }

// Input 区分 av1C 和普通帧。官方 VpxRtmpDecoder 直接读取 FourCC 后的载荷，AV1 没有额外的合成时间偏移。
func (d *av1Decoder) Input(pkt *rtmp.Packet) error {
	// VpxRtmpDecoder 对每个增强包都执行和首包相同的长度校验，不能只在建轨时检查。
	if err := checkFirstVideoPacket(pkt.Payload); err != nil {
		return err
	}
	info := parseVideoPayload(pkt.Payload)
	if info.codec != media.CodecAV1 {
		return errBadPacket
	}
	data := pkt.Payload[enhancedHeaderSize:]
	switch info.pktType {
	case rtmpPktSeqStart:
		d.track.SetExtraData(data)
	case rtmpPktCoded, rtmpPktCodedNoCTS:
		ts := uint64(pkt.Timestamp)
		frames, err := d.track.Input(media.Frame{Codec: media.CodecAV1, DTS: ts, PTS: ts, Data: data})
		if err != nil {
			return err
		}
		for _, f := range frames {
			if err := d.emit(f); err != nil {
				return err
			}
		}
	}
	return nil
}
