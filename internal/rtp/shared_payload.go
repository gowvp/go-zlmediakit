package rtp

import (
	"github.com/gowvp/go-zlmediakit/internal/media"
	pionrtp "github.com/pion/rtp"
)

// sharedPacketHeader 只保存每个播放者独立的头部元数据，不包含共享媒体负载。
type sharedPacketHeader struct {
	seq             uint16
	payloadType     uint8
	marker, enabled bool
}

// packetPayloads 提取一次普通打包生成的不可变负载，后续播放者不再重新分片或复制它。
func packetPayloads(packets []*Packet) [][]byte {
	out := make([][]byte, len(packets))
	for i, p := range packets {
		b := p.Payload()
		out[i] = b[:len(b):len(b)]
	}
	return out
}

// sharedVideoPackets 为当前会话分配独立头部和顺序号，分片内容及拥有权仍跟随源帧。
func (m *Maker) sharedVideoPackets(parts [][]byte, pts uint64, mark bool) []*Packet {
	packets := make([]*Packet, len(parts))
	for i, b := range parts {
		packets[i] = &Packet{Data: b, SampleRate: m.cfg.SampleRate, Type: media.TrackVideo, NtpStamp: pts, sizeOrSSRC: m.cfg.SSRC, shared: sharedPacketHeader{seq: m.seq, payloadType: m.cfg.PayloadType, marker: mark && i == len(parts)-1, enabled: true}}
		m.seq++
	}
	return packets
}

// ToPion 将普通网络包解析成独立的Pion头部；共享负载只读引用、不再构造TCP交织头或重新解析。
func (p *Packet) ToPion(dst *pionrtp.Packet) error {
	if !p.shared.enabled {
		return dst.Unmarshal(p.RTP())
	}
	*dst = pionrtp.Packet{Header: pionrtp.Header{Version: rtpVersion, Marker: p.shared.marker, PayloadType: p.shared.payloadType, SequenceNumber: p.shared.seq, Timestamp: p.Stamp(), SSRC: p.sizeOrSSRC}, Payload: p.Data}
	return nil
}
