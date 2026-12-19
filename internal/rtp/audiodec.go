package rtp

import (
	"encoding/binary"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// aacMaxDTSInc 是相邻 AU 时间戳增量的上限（毫秒），超出（或为负）按 0 处理。
	aacMaxDTSInc = 100
	// adtsHeaderLen 是 ADTS 头长度。
	adtsHeaderLen = 7
	// commonMaxFrameSize 是通用解包器攒一帧的上限：缓冲超过它就换新帧，防止时间戳一直不变时无限增长。
	commonMaxFrameSize = 2 * 1024
)

// AACDecoder 把 mpeg4-generic（AAC-hbr）的 RTP 包还原成 AAC 帧：包头是 AU-headers-length，
// 后面每个 AU-header 两字节，高 13 位是长度。一个包可以聚合多个 AU，一个 AU 也可以分在多个包里。
// 同一个对象只能由一个 goroutine 使用。
type AACDecoder struct {
	lastDTS uint64
	buf     []byte
}

// NewAACDecoder 创建解包器。
func NewAACDecoder() *AACDecoder { return &AACDecoder{} }

// Input 输入一个 RTP 包，返回凑齐的 AAC 帧。AU 个数为 0、AU-header 不完整的包直接忽略。
func (d *AACDecoder) Input(p *Packet) []media.Frame {
	payload := p.Payload()
	if len(payload) < 2 {
		return nil
	}
	count := int(binary.BigEndian.Uint16(payload)) >> 4
	if count == 0 || len(payload)-2 < count*2 {
		return nil
	}
	stamp := p.NtpStamp
	if d.lastDTS == 0 {
		d.lastDTS = stamp
	}
	inc := int64(stamp-d.lastDTS) / int64(count)
	if inc < 0 || inc > aacMaxDTSInc {
		inc = 0
	}
	headers := payload[2 : 2+count*2]
	data := payload[2+count*2:]
	var out []media.Frame
	for i := range count {
		size := int(binary.BigEndian.Uint16(headers[i*2:])) >> aacSizeShift
		n := min(size, len(data))
		if n <= 0 {
			break
		}
		d.buf = append(d.buf, data[:n]...)
		data = data[n:]
		if len(d.buf) >= size {
			out = append(out, d.flush(d.lastDTS+uint64(int64(i)*inc)))
		}
	}
	d.lastDTS = stamp
	return out
}

// flush 输出攒好的一帧。数据开头带 ADTS 头（不符合规范，但有些推流端会这样发）时记下前缀长度。
func (d *AACDecoder) flush(dts uint64) media.Frame {
	f := media.Frame{Codec: media.CodecAAC, DTS: dts, Data: d.buf}
	if len(d.buf) > adtsHeaderLen && d.buf[0] == 0xff && d.buf[1]&0xf0 == 0xf0 {
		f.Prefix = adtsHeaderLen
	}
	d.buf = nil
	return f
}

// CommonDecoder 是没有专用封装的编码（G.711 等）的通用解包器：同一个 RTP 时间戳的包拼成一帧，
// 时间戳变化时输出上一帧。包序号不连续时丢弃这一帧，直到遇到 marker 包或新时间戳才恢复。
type CommonDecoder struct {
	codec     media.CodecID
	buf       []byte
	dts       uint64
	lastStamp uint32
	lastSeq   uint16
	dropped   bool
}

// NewCommonDecoder 创建解包器，codec 是输出帧的编码。
func NewCommonDecoder(codec media.CodecID) *CommonDecoder { return &CommonDecoder{codec: codec} }

// NewOpusDecoder 创建 Opus RTP 解包器。
func NewOpusDecoder() *CommonDecoder { return NewCommonDecoder(media.CodecOpus) }

// NewL16Decoder 创建 L16 RTP 解包器。
func NewL16Decoder() *CommonDecoder { return NewCommonDecoder(media.CodecL16) }

// Input 输入一个 RTP 包；时间戳变化或当前帧超过 commonMaxFrameSize 时返回攒好的上一帧。
func (d *CommonDecoder) Input(p *Packet) []media.Frame {
	payload := p.Payload()
	seq := p.Seq()
	if len(payload) == 0 {
		d.lastSeq = seq
		return nil
	}
	var out []media.Frame
	if stamp := p.Stamp(); d.lastStamp != stamp || len(d.buf) > commonMaxFrameSize {
		if len(d.buf) > 0 {
			out = append(out, media.Frame{Codec: d.codec, DTS: d.dts, Data: d.buf})
		}
		d.buf = nil
		d.dts = p.NtpStamp
		d.lastStamp = stamp
		d.dropped = false
	} else if d.lastSeq != 0 && d.lastSeq+1 != seq {
		d.dropped = true
		d.buf = nil
	}
	if !d.dropped {
		d.buf = append(d.buf, payload...)
	}
	d.lastSeq = seq
	if d.dropped && p.Mark() {
		d.dropped = false
	}
	return out
}
