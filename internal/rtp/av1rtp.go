package rtp

import (
	"encoding/binary"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	av1AggHeaderSize    = 1
	av1ObuSizePresent   = 0b00000010
	av1ObuTypeSeqHeader = 1
	av1ObuTypeTemporal  = 2
	av1ObuTypeTileList  = 8
	av1ObuTypePadding   = 15
	av1MaxObusPerPacket = 3
	// 官方 AV1 长度只读 56 位，每个 LEB128 字节提供七位有效数据。
	av1MaxLEBBytes = 8
)

// AV1Encoder 按 AV1 RTP 规范把 OBU 流打成 RTP 包。
type AV1Encoder struct {
	maker       *Maker
	gotKeyframe bool
}

// NewAV1Encoder 创建 AV1 打包器。
func NewAV1Encoder(m *Maker) *AV1Encoder {
	return &AV1Encoder{maker: m}
}

// Input 输入连续 OBU 字节流；在收到带序列头的关键帧之前会丢弃普通帧。
func (e *AV1Encoder) Input(f media.Frame) []*Packet {
	data := f.Payload()
	obus := parseAV1Obus(data)
	if len(obus) == 0 {
		return nil
	}
	hasSeq := false
	for _, o := range obus {
		if av1ObuType(o.header) == av1ObuTypeSeqHeader {
			hasSeq = true
			break
		}
	}
	if !e.gotKeyframe && !hasSeq {
		return nil
	}
	e.gotKeyframe = e.gotKeyframe || hasSeq

	max := e.maker.MaxSize() - av1AggHeaderSize
	if max <= 0 {
		return nil
	}
	elements, layerIDs := av1PackObus(obus)
	return e.packetize(elements, layerIDs, max, framePTS(f), hasSeq)
}

type av1Obu struct {
	header       byte
	hasExtension bool
	extension    byte
	hasSize      bool
	payload      []byte
}

type av1RtpPart struct {
	obuIdx int
	offset int
	size   int
}

type av1Agg struct {
	z, y bool
	w    int
	n    bool
}

// packetize 将 OBU 元素按最大分片长度打包为 RTP 序列。
// 允许超长：集中处理 OBU 聚合头、分片计算与包体拼接。
func (e *AV1Encoder) packetize(elements [][]byte, layerIDs []int, max int, stamp uint64, hasSeq bool) []*Packet {
	var out []*Packet
	obuIdx, obuOff := 0, 0
	firstPacket := true
	for obuIdx < len(elements) {
		var parts []av1RtpPart
		packetLayer := -1
		for obuIdx < len(elements) && len(parts) < av1MaxObusPerPacket {
			layer := layerIDs[obuIdx]
			if len(parts) > 0 && packetLayer >= 0 && layer >= 0 && packetLayer != layer {
				break
			}
			prefix := av1PartsPrefixSize(parts)
			if prefix >= max {
				break
			}
			remain := len(elements[obuIdx]) - obuOff
			frag := min(max-prefix, remain)
			if frag == 0 {
				break
			}
			parts = append(parts, av1RtpPart{obuIdx, obuOff, frag})
			if layer >= 0 {
				packetLayer = layer
			}
			if frag < remain {
				obuOff += frag
				break
			}
			obuIdx++
			obuOff = 0
			if obuIdx < len(elements) {
				next := layerIDs[obuIdx]
				if packetLayer >= 0 && next >= 0 && packetLayer != next {
					break
				}
			}
		}
		if len(parts) == 0 {
			return out
		}
		payload, agg := av1BuildPayload(elements, parts, firstPacket && hasSeq)
		mark := obuIdx == len(elements) && obuOff == 0
		full := make([]byte, av1AggHeaderSize+len(payload))
		full[0] = agg
		copy(full[1:], payload)
		out = append(out, e.maker.Make(media.TrackVideo, full, mark, stamp))
		firstPacket = false
	}
	return out
}

// av1PartsPrefixSize 计算 OBU 分片的前缀大小总和。
func av1PartsPrefixSize(parts []av1RtpPart) int {
	n := 0
	// 计算的是加入下一个 OBU 所需的空间，原先的末段也需要长度前缀。
	for _, part := range parts {
		n += leb128Size(uint64(part.size)) + part.size
	}
	return n
}

// av1BuildPayload 构造带聚合头的 AV1 RTP 负载。
func av1BuildPayload(elements [][]byte, parts []av1RtpPart, newSeq bool) ([]byte, byte) {
	first := parts[0]
	last := parts[len(parts)-1]
	agg := av1AggHeader(first.offset != 0, last.offset+last.size < len(elements[last.obuIdx]), len(parts), newSeq)
	var buf []byte
	for i, p := range parts {
		if i+1 < len(parts) {
			buf = append(buf, writeLeb128(uint64(p.size))...)
		}
		buf = append(buf, elements[p.obuIdx][p.offset:p.offset+p.size]...)
	}
	return buf, agg
}

// av1AggHeader 生成 AV1 聚合包头字节。
func av1AggHeader(z, y bool, num int, n bool) byte {
	var h byte
	if z {
		h |= 0x80
	}
	if y {
		h |= 0x40
	}
	if num <= av1MaxObusPerPacket {
		h |= byte(num) << 4
	}
	if n {
		h |= 0x08
	}
	return h
}

// parseAV1Obus 从原始数据中过滤并解析出 AV1 OBU 列表。
func parseAV1Obus(data []byte) []av1Obu {
	var out []av1Obu
	for len(data) > 0 {
		o, n, ok := readAV1Obu(data)
		if !ok {
			return nil
		}
		t := av1ObuType(o.header)
		if t != av1ObuTypeTemporal && t != av1ObuTypeTileList && t != av1ObuTypePadding {
			out = append(out, o)
		}
		data = data[n:]
	}
	return out
}

// readAV1Obu 从字节流中读取单个完整 OBU。
func readAV1Obu(data []byte) (av1Obu, int, bool) {
	if len(data) < 1 {
		return av1Obu{}, 0, false
	}
	o := av1Obu{header: data[0]}
	off := 1
	o.hasExtension = o.header&0b00000100 != 0
	o.hasSize = o.header&av1ObuSizePresent != 0
	if o.hasExtension {
		if off >= len(data) {
			return av1Obu{}, 0, false
		}
		o.extension = data[off]
		off++
	}
	var payLen int
	if o.hasSize {
		v, n, ok := readLeb128(data[off:])
		if !ok || v > uint64(len(data)-off-n) {
			return av1Obu{}, 0, false
		}
		payLen = int(v)
		off += n
	} else {
		payLen = len(data) - off
	}
	if payLen > len(data)-off {
		return av1Obu{}, 0, false
	}
	o.payload = data[off : off+payLen]
	return o, off + payLen, true
}

// av1PackObus 规整 OBU 数组并提取图层信息。
func av1PackObus(obus []av1Obu) ([][]byte, []int) {
	elements := make([][]byte, len(obus))
	layers := make([]int, len(obus))
	for i, o := range obus {
		layers[i] = -1
		if o.hasExtension {
			layers[i] = int(o.extension & 0xF8)
		}
		hdr := []byte{o.header &^ av1ObuSizePresent}
		if o.hasExtension {
			hdr = append(hdr, o.extension)
		}
		elements[i] = append(hdr, o.payload...)
	}
	return elements, layers
}

// av1ObuType 返回 OBU 头中的类型字段。
func av1ObuType(hdr byte) int { return int(hdr&0b01111000) >> 3 }

// writeLeb128 将无符号整数编码为 LEB128 变长字节序列。
func writeLeb128(v uint64) []byte {
	var buf [10]byte
	n := 0
	for {
		b := byte(v & 0x7F)
		v >>= 7
		if v != 0 {
			b |= 0x80
		}
		buf[n] = b
		n++
		if v == 0 {
			break
		}
	}
	return buf[:n]
}

// leb128Size 计算数值对应的 LEB128 编码字节数。
func leb128Size(v uint64) int { return len(writeLeb128(v)) }

// readLeb128 只向标准库提供八个字节，允许第八字节终止，不能用第九字节补全长度。
func readLeb128(data []byte) (uint64, int, bool) {
	value, n := binary.Uvarint(data[:min(len(data), av1MaxLEBBytes)])
	return value, n, n > 0
}

// AV1Decoder 把 AV1 RTP 包还原成带 size 字段的 OBU 字节流。
type AV1Decoder struct {
	buf        []byte
	fragment   []byte
	assembling bool
	drop       bool
	gotKey     bool
	lastSeq    uint16
	hasSeq     bool
	lastStamp  uint32
	hasStamp   bool
	lastSSRC   uint32
	hasSSRC    bool
	dts        uint64
	newSeq     bool
	unitDone   bool
}

// NewAV1Decoder 创建 AV1 解包器。
func NewAV1Decoder() *AV1Decoder { return &AV1Decoder{} }

// Input 接收 RTP 包，在 marker 或时间戳切换时交付完整的时间单元。
// 允许超长：集中处理序列号、时间戳、SSRC检测、帧重组与边界刷新。
func (d *AV1Decoder) Input(p *Packet) []media.Frame {
	payload := p.Payload()
	if len(payload) < av1AggHeaderSize {
		return nil
	}
	ssrc := p.SSRC()
	if !d.hasSSRC || d.lastSSRC != ssrc {
		d.reset()
		d.lastSSRC = ssrc
		d.hasSSRC = true
	}
	seq := p.Seq()
	seqGap := d.hasSeq && seq != d.lastSeq+1
	agg := parseAV1Agg(payload[0])
	data := payload[av1AggHeaderSize:]
	stamp := p.Stamp()

	var frames []media.Frame
	if d.hasStamp && stamp != d.lastStamp {
		frames = d.finish(nil, seqGap && !d.unitDone)
		d.unitDone = false
	}
	if agg.n {
		d.reset()
		d.newSeq = true
	}
	if seqGap && !agg.n && !d.drop {
		d.dropIncomplete()
	}
	d.hasSeq = true
	d.lastSeq = seq

	if !d.drop && agg.z && !d.assembling {
		d.dropIncomplete()
	}
	if !d.drop && !d.processAV1Payload(agg, data) {
		d.dropIncomplete()
	}
	d.lastStamp = stamp
	d.hasStamp = true
	d.dts = p.NtpStamp

	if !p.Mark() {
		return frames
	}
	d.unitDone = true
	return d.finish(frames, false)
}

// finish 交付完整的时间单元。未完成分片和尾包丢失时只清除残帧，不能污染下一个时间戳。
func (d *AV1Decoder) finish(frames []media.Frame, bad bool) []media.Frame {
	if bad || d.drop || d.assembling {
		if d.newSeq {
			d.gotKey = false
		}
	} else if d.gotKey && len(d.buf) > 0 {
		frames = append(frames, media.Frame{Codec: media.CodecAV1, DTS: d.dts, PTS: d.dts, Data: d.buf})
		d.buf = nil
	}
	d.resetPartial()
	return frames
}

// dropIncomplete 丢弃未组装完成的不完整帧数据。
func (d *AV1Decoder) dropIncomplete() {
	d.drop = true
	d.fragment = d.fragment[:0]
	d.assembling = false
	d.buf = d.buf[:0]
	if d.newSeq {
		d.gotKey = false
	}
}

// resetPartial 重置部分分片状态。
func (d *AV1Decoder) resetPartial() {
	d.fragment = d.fragment[:0]
	d.assembling = false
	d.drop = false
	d.newSeq = false
	d.buf = d.buf[:0]
}

// reset 彻底重置解码器的所有序列与缓冲状态。
func (d *AV1Decoder) reset() {
	d.resetPartial()
	d.hasSeq = false
	d.hasStamp = false
	d.gotKey = false
	d.unitDone = false
}

// parseAV1Agg 解析 AV1 聚合包头各标志位。
func parseAV1Agg(b byte) av1Agg {
	return av1Agg{z: b&0x80 != 0, y: b&0x40 != 0, w: int(b&0x30) >> 4, n: b&0x08 != 0}
}

// processAV1Payload 处理单个 AV1 RTP 包体并还原 OBU 碎片。
// 允许超长：集中循环提取 LEB128 长度并组装分片数据。
func (d *AV1Decoder) processAV1Payload(agg av1Agg, data []byte) bool {
	expect := agg.w
	idx := 0
	for len(data) > 0 {
		var elem []byte
		hasSize := expect == 0 || (expect > 0 && idx < expect-1)
		if hasSize {
			sz, n, ok := readLeb128(data)
			if !ok || sz > uint64(len(data)-n) {
				return false
			}
			elem = data[n : n+int(sz)]
			data = data[n+int(sz):]
		} else {
			elem = data
			data = nil
		}
		first := idx == 0
		last := len(data) == 0
		if first && agg.z {
			if len(d.fragment) == 0 {
				return false
			}
			d.fragment = append(d.fragment, elem...)
		} else {
			if d.assembling && len(d.fragment) > 0 {
				return false
			}
			d.fragment = append(d.fragment[:0], elem...)
		}
		cont := last && agg.y
		if cont {
			d.assembling = true
		} else {
			if !d.emitAV1Obu(d.fragment) {
				return false
			}
			d.fragment = d.fragment[:0]
			d.assembling = false
		}
		idx++
	}
	if expect > 0 && idx != expect {
		return false
	}
	return true
}

// emitAV1Obu 验证并输出一个完整 OBU 到解码缓冲。
func (d *AV1Decoder) emitAV1Obu(raw []byte) bool {
	if len(raw) == 0 {
		return true
	}
	hdr := raw[0]
	hdrSize := 1
	if hdr&0b00000100 != 0 {
		if len(raw) < 2 {
			return false
		}
		hdrSize = 2
	}
	if hdr&av1ObuSizePresent != 0 {
		size, n, ok := readLeb128(raw[hdrSize:])
		if !ok || size != uint64(len(raw)-hdrSize-n) {
			return false
		}
		d.buf = append(d.buf, raw...)
	} else {
		d.buf = append(d.buf, hdr|av1ObuSizePresent)
		if hdrSize == 2 {
			d.buf = append(d.buf, raw[1])
		}
		payload := raw[hdrSize:]
		d.buf = append(d.buf, writeLeb128(uint64(len(payload)))...)
		d.buf = append(d.buf, payload...)
	}
	if av1ObuType(hdr) == av1ObuTypeSeqHeader {
		d.gotKey = true
	}
	return true
}
