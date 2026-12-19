package rtp

import (
	"encoding/binary"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// mpeg12HeaderSize 是 RFC 2250 MPEG 音频专用头长度：16 位保留加 16 位分片偏移。
	mpeg12HeaderSize = 4
)

// MPEG12Encoder 按 RFC 2250 给 MP3、MP2 音频帧打 RTP 包，负载前带 4 字节分片头。
type MPEG12Encoder struct {
	maker *Maker
}

// NewMPEG12Encoder 创建 MPEG-1/2 音频 RTP 打包器。
func NewMPEG12Encoder(m *Maker) *MPEG12Encoder {
	return &MPEG12Encoder{maker: m}
}

// Input 打包一帧；超过 MTU 时按 frag_offset 分片，仅最后一包 marker 置位。
func (e *MPEG12Encoder) Input(f media.Frame) []*Packet {
	ptr := f.Payload()
	remain := len(ptr)
	max := e.maker.MaxSize() - mpeg12HeaderSize
	if max <= 0 {
		return nil
	}
	var out []*Packet
	offset := 0
	for remain > 0 {
		n := min(remain, max)
		mark := n == remain
		payload := make([]byte, mpeg12HeaderSize+n)
		binary.BigEndian.PutUint16(payload[2:], uint16(offset))
		copy(payload[mpeg12HeaderSize:], ptr[:n])
		out = append(out, e.maker.Make(media.TrackAudio, payload, mark, f.DTS))
		ptr = ptr[n:]
		remain -= n
		offset += n
	}
	return out
}

// MPEG12Decoder 把 RFC 2250 分片的 MPEG 音频 RTP 包还原成一帧。
type MPEG12Decoder struct {
	codec   media.CodecID
	buf     []byte
	dts     uint64
	lastSeq uint16
}

// NewMPEG12Decoder 创建解包器，codec 填 CodecMP3 或 CodecMP2A。
func NewMPEG12Decoder(codec media.CodecID) *MPEG12Decoder {
	return &MPEG12Decoder{codec: codec}
}

// Input 按编码区分逐包出帧与分片重组，保持两种 MPEG 音频各自的行为。
func (d *MPEG12Decoder) Input(p *Packet) []media.Frame {
	payload := p.Payload()
	seq := p.Seq()
	if len(payload) <= mpeg12HeaderSize {
		return nil
	}
	// 官方 MP3RtpDecoder 每个有效包都单独出帧，时间戳为零。MP2 才根据偏移和 marker 拼帧。
	if d.codec == media.CodecMP3 {
		return []media.Frame{{Codec: d.codec, Data: payload[mpeg12HeaderSize:]}}
	}
	fragOff := binary.BigEndian.Uint16(payload[2:4])
	es := payload[mpeg12HeaderSize:]

	var out []media.Frame
	if fragOff == 0 {
		out = d.flushPending()
		d.dts = p.NtpStamp
	} else if len(d.buf) == 0 {
		d.lastSeq = seq
		return nil
	} else if d.lastSeq+1 != seq {
		d.buf = nil
		d.lastSeq = seq
		return nil
	}

	d.buf = append(d.buf, es...)
	d.lastSeq = seq
	if p.Mark() {
		out = append(out, media.Frame{Codec: d.codec, DTS: d.dts, Data: d.buf})
		d.buf = nil
	}
	return out
}

// flushPending 刷新输出缓冲中暂存的未完成帧。
func (d *MPEG12Decoder) flushPending() []media.Frame {
	if len(d.buf) == 0 {
		return nil
	}
	f := media.Frame{Codec: d.codec, DTS: d.dts, Data: d.buf}
	d.buf = nil
	return []media.Frame{f}
}
