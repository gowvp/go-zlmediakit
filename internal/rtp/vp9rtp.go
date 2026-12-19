package rtp

import (
	"bytes"

	"github.com/pion/rtp/codecs"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	vp9IBit = 0x80
	vp9PBit = 0x40
	vp9BBit = 0x08
	vp9EBit = 0x04
	// L 位表示帧号后有分层信息，帧号的 M 位表示还有第二个字节。
	vp9LBit = 0x20
	vp9MBit = 0x80
	// 层号占三位，Pion v1.10.6 仅接受 0 到 4。
	vp9SIDMask    = 0x0e
	vp9PionMaxSID = 4
)

// VP9Encoder 按非灵活模式给 VP9 帧打 RTP，行为和官方 VP9RtpEncoder 一致。
type VP9Encoder struct {
	maker *Maker
	picID uint16
}

// NewVP9Encoder 创建 VP9 打包器。
func NewVP9Encoder(m *Maker) *VP9Encoder { return &VP9Encoder{maker: m} }

// Input 输入一整帧 VP9 码流并按 MTU 分片。
func (e *VP9Encoder) Input(f media.Frame) []*Packet {
	e.picID++
	if e.picID > 0x7FFF {
		e.picID = 0
	}
	hdr := make([]byte, 3)
	hdr[0] = vp9BBit
	if !f.IsKey() {
		hdr[0] |= vp9PBit
	}
	hdr[0] |= vp9IBit
	hdr[1] = 0x80 | byte((e.picID>>8)&0x7F)
	hdr[2] = byte(e.picID)
	max := e.maker.MaxSize() - len(hdr)
	data := f.Payload()
	var out []*Packet
	off := 0
	for off < len(data) {
		n := min(len(data)-off, max)
		mark := off+n >= len(data)
		if mark {
			hdr[0] |= vp9EBit
		}
		payload := make([]byte, len(hdr)+n)
		copy(payload, hdr)
		copy(payload[len(hdr):], data[off:off+n])
		out = append(out, e.maker.Make(media.TrackVideo, payload, mark, framePTS(f)))
		hdr[0] &^= vp9BBit
		off += n
	}
	return out
}

// VP9Decoder 按轨道保存分片和丢帧状态，分层信息由描述符决定。
type VP9Decoder struct{ vpFrameBuffer }

// NewVP9Decoder 等到带 B 位的起始包才开始拼帧，防止输出残帧。
func NewVP9Decoder() *VP9Decoder { return &VP9Decoder{vpFrameBuffer{frameDrop: true}} }

// Input 用 Pion 跳过图层和参考帧描述符，畸形头按官方行为丢弃整组。
func (d *VP9Decoder) Input(p *Packet) []media.Frame {
	defer d.trackSeq(p.Seq())
	payload := p.Payload()
	if len(payload) == 0 {
		return nil
	}
	var desc codecs.VP9Packet
	data, err := desc.Unmarshal(vp9LayerPayload(payload))
	if err != nil || len(data) == 0 {
		d.gopDropped = true
		d.frameDrop = true
		d.buf = nil
		return nil
	}
	return d.input(p, media.CodecVP9, data, desc.B, desc.E)
}

// vp9LayerPayload 只在 SID 超出 Pion 范围时，在副本中清除层号。官方按三位读取，
// 分片重组只使用 B/E 位，其他描述符字段和截断检查仍交给 Pion。
func vp9LayerPayload(payload []byte) []byte {
	if len(payload) < 2 || payload[0]&vp9LBit == 0 {
		return payload
	}
	layer := 1
	if payload[0]&vp9IBit != 0 {
		layer++
		if payload[1]&vp9MBit != 0 {
			layer++
		}
	}
	if layer >= len(payload) || (payload[layer]&vp9SIDMask)>>1 <= vp9PionMaxSID {
		return payload
	}
	data := bytes.Clone(payload)
	data[layer] &^= vp9SIDMask
	return data
}
