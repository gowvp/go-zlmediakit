package rtp

import (
	"encoding/binary"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// annexBPrefix 是解包后每个 NAL 前面加的 4 字节起始码。
var annexBPrefix = []byte{0, 0, 0, 1}

const (
	// h264FUHeaderSize 是 FU-A 包的 FU indicator 加 FU header。
	h264FUHeaderSize = 2
	// h264NALRefMask 取出 FU indicator 里的 F、NRI 位。
	h264NALRefMask = 0xe0
)

// videoDepacketizer 是 H264、H265 解包器共用的状态：官方版的两个解包器逻辑相同，只有封装类型不同。
// 它记录当前正在拼的 NAL、丢包状态和 dts 推算。
type videoDepacketizer struct {
	codec          media.CodecID
	buf            []byte
	shareFragments bool
	fragments      *nalFragments
	pts            uint64
	gopDropped     bool
	isGop          bool
	lastSeq        uint16
	fuDropped      bool
	dts            media.DtsGenerator
	out            []media.Frame
}

// isKeyOrConfig 判断当前缓冲里的 NAL 是不是关键帧或配置帧。
func (d *videoDepacketizer) isKeyOrConfig() bool {
	f := media.Frame{Codec: d.codec, Data: d.buf, Prefix: len(annexBPrefix)}
	if d.fragments != nil {
		preview := d.fragments.preview()
		f.Data = preview[:]
	}
	return f.IsKey() || f.IsConfig()
}

// single 把一个完整 NAL 当作一帧输出，返回它是不是关键帧或配置帧。
func (d *videoDepacketizer) single(nal []byte, stamp uint64) bool {
	d.fragments = nil
	d.buf = append(append(d.buf[:0], annexBPrefix...), nal...)
	d.pts = stamp
	key := d.isKeyOrConfig()
	d.output()
	return key
}

// output 给当前 NAL 算出 dts 并输出：可丢弃的帧（SEI、AUD）dts 等于 pts，其余用排序算法推算；
// 丢包之后只有关键帧能让输出恢复，配置帧不受影响。
func (d *videoDepacketizer) output() {
	f := media.Frame{Codec: d.codec, PTS: d.pts, Data: d.buf, Prefix: len(annexBPrefix)}
	if d.shareFragments && d.codec == media.CodecH264 && d.fragments == nil && len(d.buf) > len(annexBPrefix) {
		if compact, ok := media.CompactH264Filler(d.pts, d.buf[len(annexBPrefix):]); ok {
			f = compact
		}
	}
	if d.fragments != nil {
		f = media.NewFragmentedNAL(d.codec, d.pts, d.fragments.header, d.fragments.headerLen, d.fragments.parts, d.fragments.size)
		d.fragments = nil
	}
	if f.IsDroppable() {
		f.DTS = d.pts
	} else {
		f.DTS, _ = d.dts.Dts(d.pts) // 尽力清理：队列未满时 Dts 仍返回估算时间戳
	}
	if f.IsKey() && d.gopDropped {
		d.gopDropped = false
	}
	if !d.gopDropped || f.IsConfig() {
		d.out = append(d.out, f)
	}
	d.buf = nil
}

// finish 在每个包处理完后更新序号状态，返回这个包是否是新的一组关键帧的开头。
func (d *videoDepacketizer) finish(seq uint16, isGop bool) bool {
	lastIsGop := d.isGop
	d.isGop = isGop
	if !d.gopDropped && seq != d.lastSeq+1 && d.lastSeq != 0 {
		d.gopDropped = true
	}
	d.lastSeq = seq
	return isGop && !lastIsGop
}

// GOPDropped 返回当前解包器的丢包恢复状态，只能由输入包的所有者读取。
func (d *videoDepacketizer) GOPDropped() bool { return d.gopDropped }

// takeFrames 取走并清空已输出的帧。
func (d *videoDepacketizer) takeFrames() []media.Frame {
	out := d.out
	d.out = nil
	return out
}

// H264Decoder 把 H.264 的 RTP 包还原成 NAL（一个 NAL 一帧，带 4 字节起始码）。
// 行为和官方版一致：支持单 NAL、STAP-A、FU-A；丢包后丢弃不完整的帧，直到下一个关键帧才恢复输出。
// 同一个对象只能由一个 goroutine 使用。
type H264Decoder struct {
	videoDepacketizer
}

// NewH264Decoder 创建解包器。
func NewH264Decoder() *H264Decoder {
	return &H264Decoder{videoDepacketizer{codec: media.CodecH264}}
}

// NewOwnedH264Decoder 仅用于拥有不可变RTP Packet输入的路径。
func NewOwnedH264Decoder() *H264Decoder {
	return &H264Decoder{videoDepacketizer{codec: media.CodecH264, shareFragments: true}}
}

// Input 输入一个按序到达的 RTP 包，返回还原出的帧，以及这个包是不是新一组关键帧的开头（用来标记环形缓存的起点）。
func (d *H264Decoder) Input(p *Packet) (frames []media.Frame, gopStart bool) {
	isGop := d.decode(p)
	gopStart = d.finish(p.Seq(), isGop)
	frames = d.takeFrames()
	for i := range frames {
		frames[i].H264Boundary = media.H264BoundaryMore
		if i == len(frames)-1 && p.Mark() {
			frames[i].H264Boundary = media.H264BoundaryEnd
		}
	}
	return frames, gopStart
}

// decode 按 NAL 类型分流：24 是 STAP-A，28 是 FU-A，1 到 23 是单 NAL，其他类型不支持，标记丢包状态。
func (d *H264Decoder) decode(p *Packet) bool {
	payload := p.Payload()
	if len(payload) == 0 {
		return false
	}
	stamp := p.NtpStamp
	switch t := payload[0] & h264NALTypeMask; {
	case t == h264NALTypeSTAPA:
		return d.stapA(payload[1:], stamp)
	case t == h264NALTypeFUA:
		if len(payload) < h264FUHeaderSize {
			d.gopDropped = true
			return false
		}
		return d.fuA(payload, stamp, p.Seq())
	case t < h264NALTypeSTAPA:
		return d.single(payload, stamp)
	}
	d.gopDropped = true
	return false
}

// stapA 拆开 STAP-A 里的每个 NAL。长度为零或超出包的末尾就标记丢包并停止。
func (d *H264Decoder) stapA(data []byte, stamp uint64) bool {
	haveKey := false
	for pos := 0; pos+2 < len(data); {
		n := int(binary.BigEndian.Uint16(data[pos:]))
		if n == 0 || pos+2+n > len(data) {
			d.gopDropped = true
			break
		}
		pos += 2
		if d.single(data[pos:pos+n], stamp) {
			haveKey = true
		}
		pos += n
	}
	return haveKey
}

// fuA 拼接 FU-A 分片：开始包新建 NAL，中间和结尾包的序号必须连续，否则丢掉这个 NAL；结尾包输出。
func (d *H264Decoder) fuA(payload []byte, stamp uint64, seq uint16) bool {
	fu := payload[1]
	start, end := fu&fuStartBit != 0, fu&fuEndBit != 0
	if start {
		d.beginFU([2]byte{payload[0]&h264NALRefMask | fu&h264NALTypeMask}, 1)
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
	d.appendFU(payload[h264FUHeaderSize:])
	if !end {
		return start && d.isKeyOrConfig()
	}
	d.fuDropped = true
	d.output()
	return false
}
