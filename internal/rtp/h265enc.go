package rtp

import "github.com/gowvp/go-zlmediakit/internal/media"

const (
	// h265NALType 取出 H.265 NAL 头第一个字节里的类型（第 1 到 6 位）。
	h265NALTypeShift = 1
	h265NALTypeMask  = 0x3f
	// h265NALTypeVPS、SPS、PPS 是参数集的 NAL 类型。
	h265NALTypeVPS = 32
	h265NALTypeSPS = 33
	h265NALTypePPS = 34
	// h265NALTypeAP 和 h265NALTypeFU 是 RTP 封装类型：聚合包和分片单元。
	h265NALTypeAP = 48
	h265NALTypeFU = 49
	// h265FUHeaderSize 是 FU 包的 2 字节负载头加 1 字节 FU 头。
	h265FUHeaderSize = 3
	// h265NALHeaderSize 是 H.265 NAL 头的长度。
	h265NALHeaderSize = 2
)

// H265Encoder 把 H.265 的 NAL 打成 RTP 包，输入约定和 H264Encoder 一样（一个 NAL 一帧）。
// 行为和官方版一致：关键帧前补发 VPS、SPS、PPS（三个缺一个就都不补）；放得进一个包的 NAL 直接用单 NAL 包，
// 放不下用 FU 分片；marker 的置位规则同 H264Encoder。H.265 没有 STAP-A 对应的选项，所以 VideoOptions.StapA 不起作用。
type H265Encoder struct {
	maker *Maker
	opt   VideoOptions
	vps   *media.Frame
	sps   *media.Frame
	pps   *media.Frame
	last  *media.Frame
}

// NewH265Encoder 创建打包器。
func NewH265Encoder(m *Maker, opt VideoOptions) *H265Encoder {
	return &H265Encoder{maker: m, opt: opt}
}

// Input 输入一个 NAL，返回此刻可以发出的 RTP 包。VPS、SPS、PPS 只缓存，不单独发出。
func (e *H265Encoder) Input(f media.Frame) []*Packet {
	switch nalByte(f, 0) >> h265NALTypeShift & h265NALTypeMask {
	case h265NALTypeVPS:
		e.vps = &f
		return nil
	case h265NALTypeSPS:
		e.sps = &f
		return nil
	case h265NALTypePPS:
		e.pps = &f
		return nil
	}
	if e.opt.LowLatency {
		out := e.Flush()
		return append(out, e.packFrame(f, true)...)
	}
	var out []*Packet
	if e.last != nil {
		out = e.packFrame(*e.last, framePTS(*e.last) != framePTS(f))
	}
	e.last = &f
	return out
}

// Flush 把缓存的最后一个 NAL 立刻发出（marker 置位）。
func (e *H265Encoder) Flush() []*Packet {
	if e.last == nil {
		return nil
	}
	last := *e.last
	e.last = nil
	return e.packFrame(last, true)
}

// packFrame 打包一个 NAL：关键帧前先补发 VPS、SPS、PPS，缺任何一个就不补。
func (e *H265Encoder) packFrame(f media.Frame, mark bool) []*Packet {
	var out []*Packet
	pts := framePTS(f)
	if f.IsKey() && e.vps != nil && e.sps != nil && e.pps != nil {
		for _, c := range []*media.Frame{e.vps, e.sps, e.pps} {
			out = append(out, e.packNAL(c.Payload(), pts, false)...)
		}
	}
	return markKeyStart(append(out, e.pack(f, pts, mark)...), f.IsKey())
}

// pack 只共享普通NAL的分片载荷，保留会话自己的 VPS/SPS/PPS补发和RTP头状态。
func (e *H265Encoder) pack(f media.Frame, pts uint64, mark bool) []*Packet {
	if e.maker.cfg.ShareVideoPayloads && !e.maker.measureOnly && !f.IsConfig() {
		parts, ok := f.SharedRTCPayloads(e.maker.cfg.MTU, false, func() [][]byte {
			maker := *e.maker
			enc := H265Encoder{maker: &maker, opt: e.opt}
			return packetPayloads(enc.packNAL(f.Payload(), 0, false))
		})
		if ok {
			return e.maker.sharedVideoPackets(parts, pts, mark)
		}
	}
	return e.packNAL(f.Payload(), pts, mark)
}

// packNAL 放得进一个包就发单 NAL 包，否则 FU 分片。
func (e *H265Encoder) packNAL(nal []byte, pts uint64, mark bool) []*Packet {
	if len(nal) == 0 {
		return nil
	}
	if len(nal) <= e.maker.MaxSize() {
		return []*Packet{e.maker.Make(media.TrackVideo, nal, mark, pts)}
	}
	return e.packFU(nal, pts, mark)
}

// packFU 用 FU 分片：负载头固定写 49 类型并保留原 NAL 头第二个字节，FU 头带开始、结束标志和原类型。
// NAL 头第一个字节里的 F 位和 LayerId 高位不保留，和官方一致。
func (e *H265Encoder) packFU(nal []byte, pts uint64, mark bool) []*Packet {
	if len(nal) < h265NALHeaderSize {
		return nil
	}
	size := e.maker.MaxSize() - h265FUHeaderSize
	nalType := nal[0] >> h265NALTypeShift & h265NALTypeMask
	var out []*Packet
	for offset, start := h265NALHeaderSize, true; ; start = false {
		flags, end := nalType, false
		if len(nal) <= offset+size {
			size, end = len(nal)-offset, true
			flags |= fuEndBit
		} else if start {
			flags |= fuStartBit
		}
		prefix := []byte{h265NALTypeFU << h265NALTypeShift, nal[1], flags}
		out = append(out, e.maker.makeParts(media.TrackVideo, prefix, nal[offset:offset+size], end && mark, pts))
		offset += size
		if end {
			return out
		}
	}
}
