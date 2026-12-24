package rtp

import (
	"encoding/binary"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// h265FUMinSize 是 FU 包的最小长度：2 字节负载头加 1 字节 FU 头，再至少 1 字节数据。
	h265FUMinSize = 4
	// h265NALKeepMask 是 FU 还原 NAL 头第一个字节时从负载头保留的位：F 位和 LayerId 最高位。
	h265NALKeepMask = 0x81
	// h265FUTypeMask 取出 FU 头里的原 NAL 类型。
	h265FUTypeMask = 0x3f
)

// H265Decoder 把 H.265 的 RTP 包还原成 NAL（一个 NAL 一帧，带 4 字节起始码），
// 支持单 NAL、聚合包（AP）和分片单元（FU）。不支持带 DONL 字段的 RTP 流（官方版默认也不用）。
// 丢包处理和 H264Decoder 一样。同一个对象只能由一个 goroutine 使用。
type H265Decoder struct {
	videoDepacketizer
}

// NewH265Decoder 创建解包器。
func NewH265Decoder() *H265Decoder {
	return &H265Decoder{videoDepacketizer{codec: media.CodecH265}}
}

// NewOwnedH265Decoder 仅用于拥有不可变RTP Packet输入的路径。
func NewOwnedH265Decoder() *H265Decoder {
	return &H265Decoder{videoDepacketizer{codec: media.CodecH265, shareFragments: true}}
}

// Input 输入一个按序到达的 RTP 包，返回还原出的帧，以及这个包是不是新一组关键帧的开头。
func (d *H265Decoder) Input(p *Packet) (frames []media.Frame, gopStart bool) {
	isGop := d.decode(p)
	gopStart = d.finish(p.Seq(), isGop)
	return d.takeFrames(), gopStart
}

// decode 按 NAL 类型分流：48 是聚合包，49 是分片单元，小于 48 是单 NAL，其他类型不支持。
func (d *H265Decoder) decode(p *Packet) bool {
	payload := p.Payload()
	if len(payload) == 0 {
		return false
	}
	stamp := p.NtpStamp
	switch t := payload[0] >> h265NALTypeShift & h265NALTypeMask; {
	case t == h265NALTypeAP:
		return d.ap(payload, stamp)
	case t == h265NALTypeFU:
		if len(payload) < h265FUMinSize {
			d.gopDropped = true
			return false
		}
		return d.fu(payload, stamp, p.Seq())
	case t < h265NALTypeAP:
		return d.single(payload, stamp)
	}
	d.gopDropped = true
	return false
}

// ap 拆开聚合包里的每个 NAL；任何一处长度不够就标记丢包并停止。
func (d *H265Decoder) ap(payload []byte, stamp uint64) bool {
	haveKey := false
	data := payload[min(h265NALHeaderSize, len(payload)):]
	if len(payload) < h265NALHeaderSize {
		d.gopDropped = true
		return false
	}
	for len(data) > 0 {
		if len(data) < 2 {
			d.gopDropped = true
			return haveKey
		}
		n := int(binary.BigEndian.Uint16(data))
		data = data[2:]
		if len(data) < n {
			d.gopDropped = true
			return haveKey
		}
		if d.single(data[:n], stamp) {
			haveKey = true
		}
		data = data[n:]
	}
	return haveKey
}

// fu 拼接分片单元，规则同 H264Decoder.fuA：开始包按 FU 头里的类型和负载头重建 NAL 头。
func (d *H265Decoder) fu(payload []byte, stamp uint64, seq uint16) bool {
	flags := payload[2]
	start, end := flags&fuStartBit != 0, flags&fuEndBit != 0
	if start {
		typ := flags & h265FUTypeMask
		d.beginFU([2]byte{typ<<h265NALTypeShift | payload[0]&h265NALKeepMask, payload[1]}, 2)
		d.pts = stamp
		d.fuDropped = false
	}
	if d.fuDropped {
		return false
	}
	if !start && seq != d.lastSeq+1 {
		d.fuDropped = true
		d.clearFU()
		return false
	}
	data := payload[h265FUHeaderSize:]
	if len(data) < 1 {
		d.gopDropped = true
		return false
	}
	d.appendFU(data)
	if !end {
		return start && d.isKeyOrConfig()
	}
	d.fuDropped = true
	d.output()
	return false
}
