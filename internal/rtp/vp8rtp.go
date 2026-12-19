package rtp

import (
	"github.com/pion/rtp/codecs"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	vp8NBit = 0x20
	vp8SBit = 0x10
)

// VP8Encoder 按 RFC 7741 给 VP8 帧打 RTP：首包带 S 位的描述符，后续包只保留 X/N 等必要位。
type VP8Encoder struct {
	maker *Maker
}

// NewVP8Encoder 创建 VP8 打包器。
func NewVP8Encoder(m *Maker) *VP8Encoder { return &VP8Encoder{maker: m} }

// Input 输入一整帧 VP8 码流（含 payload），按 MTU 分片。
func (e *VP8Encoder) Input(f media.Frame) []*Packet {
	// 官方 VP8 帧不可丢，所有包置 N，仅首片置 S，不携带 PictureID。
	hdr := []byte{vp8NBit | vp8SBit}
	max := e.maker.MaxSize() - len(hdr)
	if max <= 0 {
		return nil
	}
	data := f.Payload()
	var out []*Packet
	off := 0
	for off < len(data) {
		n := min(len(data)-off, max)
		mark := off+n >= len(data)
		payload := make([]byte, len(hdr)+n)
		copy(payload, hdr)
		copy(payload[len(hdr):], data[off:off+n])
		out = append(out, e.maker.Make(media.TrackVideo, payload, mark, framePTS(f)))
		hdr[0] &^= vp8SBit
		off += n
	}
	return out
}

// VP8Decoder 保留按轨道独立的帧重组状态，避免多路推流互相干扰。
type VP8Decoder struct{ vpFrameBuffer }

// NewVP8Decoder 从完整分区起点开始接收，避免把流中途收到的尾片当成首帧。
func NewVP8Decoder() *VP8Decoder { return &VP8Decoder{vpFrameBuffer{frameDrop: true}} }

// Input 用 Pion 解析包括 TL0PICIDX 和时域层的完整描述符，坏头只更新序号。
func (d *VP8Decoder) Input(p *Packet) []media.Frame {
	defer d.trackSeq(p.Seq())
	var desc codecs.VP8Packet
	data, err := desc.Unmarshal(p.Payload())
	if err != nil {
		return nil
	}
	return d.input(p, media.CodecVP8, data, desc.S == 1 && desc.PID == 0, p.Mark())
}

// vpFrameBuffer 按帧收集 VP8、VP9 分片。缺片后丢弃当前帧，等下一个关键帧恢复。
type vpFrameBuffer struct {
	buf                   []byte
	pts                   uint64
	gopDropped, frameDrop bool
	lastSeq               uint16
	dts                   media.DtsGenerator
}

// trackSeq 在处理完当前包后记下序号，保持官方发现丢包的时机。
func (d *vpFrameBuffer) trackSeq(seq uint16) {
	if d.lastSeq != 0 && d.lastSeq+1 != seq {
		d.gopDropped = true
	}
	d.lastSeq = seq
}

// input 根据首尾标志重组同一帧。是否恢复要看完整帧的同步字，不能从尾片推断。
func (d *vpFrameBuffer) input(p *Packet, codec media.CodecID, data []byte, start, end bool) []media.Frame {
	if start {
		d.buf = d.buf[:0]
		d.pts = p.NtpStamp
		d.frameDrop = false
	}
	if d.frameDrop || (!start && d.lastSeq+1 != p.Seq()) {
		d.frameDrop = true
		d.buf = d.buf[:0]
		return nil
	}
	d.buf = append(d.buf, data...)
	if !end {
		return nil
	}
	d.frameDrop = true
	f := media.Frame{Codec: codec, PTS: d.pts, Data: d.buf}
	d.buf = nil
	var ready bool
	if f.DTS, ready = d.dts.Dts(d.pts); !ready {
		f.DTS = d.pts
	}
	if f.IsKey() {
		d.gopDropped = false
	}
	if d.gopDropped || len(f.Data) == 0 {
		return nil
	}
	return []media.Frame{f}
}
