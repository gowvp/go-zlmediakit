package rtp

import "github.com/gowvp/go-zlmediakit/internal/media"

const (
	// h264NALTypeMask 取出 H.264 NAL 头里的类型（低 5 位）。
	h264NALTypeMask = 0x1f
	// h264NALTypeSPS 和 h264NALTypePPS 是参数集的 NAL 类型。
	h264NALTypeSPS = 7
	h264NALTypePPS = 8
	// h264NALTypeSTAPA 和 h264NALTypeFUA 是 RTP 封装类型：单一时间聚合包和分片单元。
	h264NALTypeSTAPA = 24
	h264NALTypeFUA   = 28
	// fuStartBit 和 fuEndBit 是 FU 头里的开始、结束标志。
	fuStartBit = 0x80
	fuEndBit   = 0x40
	// stapAHeaderSize 是 STAP-A 包里 1 字节包头加 2 字节 NAL 长度。
	stapAHeaderSize = 3
)

// VideoOptions 是视频打包器的配置，对应 config.ini 的 [rtp] 章节。
type VideoOptions struct {
	// StapA 对应 rtp.h264_stap_a：H.264 的小 NAL 用 STAP-A 封装，关闭时用单 NAL 包。
	StapA bool
	// LowLatency 对应 rtp.lowLatency：每个 NAL 立刻出包并置 marker，不再等下一帧确认时间戳变化。
	LowLatency bool
}

// H264Encoder 把 H.264 的 NAL 打成 RTP 包。输入是一个 NAL 一帧（media.Frame 的 Prefix 是起始码长度），
// 行为和官方版一致：关键帧前补发 SPS 和 PPS；小 NAL 默认用只含一个 NAL 的 STAP-A；
// marker 位只在时间戳变化前的最后一个包上置位，所以每个 NAL 要等到下一帧到来才知道能不能置位。
type H264Encoder struct {
	maker *Maker
	opt   VideoOptions
	sps   *media.Frame
	pps   *media.Frame
	last  *media.Frame
}

// NewH264Encoder 创建打包器。
func NewH264Encoder(m *Maker, opt VideoOptions) *H264Encoder {
	return &H264Encoder{maker: m, opt: opt}
}

// Input 输入一个 NAL，返回此刻可以发出的 RTP 包。SPS、PPS 只缓存，不单独发出。
func (e *H264Encoder) Input(f media.Frame) []*Packet {
	switch nalByte(f, 0) & h264NALTypeMask {
	case h264NALTypeSPS:
		e.sps = &f
		return nil
	case h264NALTypePPS:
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

// Flush 把缓存的最后一个 NAL 立刻发出（marker 置位），流结束或切换时调用。
func (e *H264Encoder) Flush() []*Packet {
	if e.last == nil {
		return nil
	}
	last := *e.last
	e.last = nil
	return e.packFrame(last, true)
}

// packFrame 打包一个 NAL：关键帧前先补发 SPS 和 PPS（它们和关键帧时间戳相同，所以 marker 为假）。
func (e *H264Encoder) packFrame(f media.Frame, mark bool) []*Packet {
	var out []*Packet
	pts := framePTS(f)
	if f.IsKey() && e.sps != nil && e.pps != nil {
		out = append(out, e.packNAL(e.sps.Payload(), pts, false)...)
		out = append(out, e.packNAL(e.pps.Payload(), pts, false)...)
	}
	return markKeyStart(append(out, e.pack(f, pts, mark)...), f.IsKey())
}

// pack 只共享普通NAL的分片载荷；SPS/PPS补发、结束位、序号和时间戳均留在该会话。
func (e *H264Encoder) pack(f media.Frame, pts uint64, mark bool) []*Packet {
	if e.maker.cfg.ShareVideoPayloads && !e.maker.measureOnly && !f.IsConfig() {
		parts, ok := f.SharedRTCPayloads(e.maker.cfg.MTU, e.opt.StapA, func() [][]byte {
			maker := *e.maker
			enc := H264Encoder{maker: &maker, opt: e.opt}
			return packetPayloads(enc.packNAL(f.Payload(), 0, false))
		})
		if ok {
			return e.maker.sharedVideoPackets(parts, pts, mark)
		}
	}
	return e.packNAL(f.Payload(), pts, mark)
}

// packNAL 按长度选封装：放得进一个包就用小帧封装，否则用 FU-A 分片。
func (e *H264Encoder) packNAL(nal []byte, pts uint64, mark bool) []*Packet {
	if len(nal) == 0 {
		return nil
	}
	if len(nal)+stapAHeaderSize <= e.maker.MaxSize() {
		return e.packSmall(nal, pts, mark)
	}
	return e.packFU(nal, pts, mark)
}

// packSmall 按 rtp.h264_stap_a 选择封装：STAP-A（只含这一个 NAL）或单 NAL 包。
func (e *H264Encoder) packSmall(nal []byte, pts uint64, mark bool) []*Packet {
	if !e.opt.StapA {
		return []*Packet{e.maker.Make(media.TrackVideo, nal, mark, pts)}
	}
	prefix := []byte{nal[0]&^h264NALTypeMask | h264NALTypeSTAPA, byte(len(nal) >> 8), byte(len(nal))}
	return []*Packet{e.maker.makeParts(media.TrackVideo, prefix, nal, mark, pts)}
}

// packFU 用 FU-A 分片。NAL 长度刚好比单包上限小 1 到 2 字节、放不下 STAP-A 时，
// 退回小帧封装（官方就是这样，所以 STAP-A 包可能比 MTU 多 1 到 2 字节）。
func (e *H264Encoder) packFU(nal []byte, pts uint64, mark bool) []*Packet {
	size := e.maker.MaxSize() - 2
	if len(nal) <= size+1 {
		return e.packSmall(nal, pts, mark)
	}
	indicator := nal[0]&^h264NALTypeMask | h264NALTypeFUA
	header := nal[0] & h264NALTypeMask
	var out []*Packet
	for offset, start := 1, true; ; start = false {
		end := false
		if !start && len(nal) <= offset+size {
			size = len(nal) - offset
			end = true
		}
		h := header
		if start {
			h |= fuStartBit
		}
		if end {
			h |= fuEndBit
		}
		prefix := []byte{indicator, h}
		out = append(out, e.maker.makeParts(media.TrackVideo, prefix, nal[offset:offset+size], end && mark, pts))
		offset += size
		if end {
			return out
		}
	}
}

// nalByte 返回帧去掉起始码后的第 i 个字节，不够长返回 0。
func nalByte(f media.Frame, i int) byte {
	p := f.Payload()
	if i >= len(p) {
		return 0
	}
	return p[i]
}

// framePTS 返回帧的显示时间戳；PTS 为 0 表示和 DTS 相同。
func framePTS(f media.Frame) uint64 {
	if f.PTS == 0 {
		return f.DTS
	}
	return f.PTS
}

// markKeyStart 把关键帧输出的第一个包（有参数集时是 VPS/SPS）标为关键帧起点，
// 合并写缓冲据此在关键帧边界刷出，和官方把关键帧首包标成 key_pos 一致。
func markKeyStart(pkts []*Packet, key bool) []*Packet {
	if key && len(pkts) > 0 {
		pkts[0].KeyStart = true
	}
	return pkts
}
