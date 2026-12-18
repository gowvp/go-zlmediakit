// Package rtptest 生成 GB28181 风格的测试码流：把 H.264 Annex-B 素材打成 PS，再切成 RTP 包。
// 单元测试和黑盒对照测试共用它，保证两边喂给官方版和 Go 版的是同一份字节。
package rtptest

import (
	"encoding/binary"
	"errors"

	"github.com/gowvp/go-zlmediakit/internal/mpegps"
)

// 生成参数的默认值。
const (
	// DefaultMTU 是每个 RTP 包的负载上限，接近以太网的常见值。
	DefaultMTU = 1400
	// DefaultPT 是 PS 负载的类型，和 rtp_proxy.ps_pt 的默认值一致。
	DefaultPT = 96
	// clock 是 PS 流的时间戳基准时钟（90kHz）。
	clock = 90000
)

// Options 是生成 RTP 包的参数。
type Options struct {
	SSRC     uint32
	PT       uint8
	MTU      int
	StartSeq uint16
	// FPS 是帧率，决定相邻帧的时间戳间隔；为 0 按 25 算。
	FPS int
	// BaseStamp 是第一帧的时间戳（90kHz）。
	BaseStamp uint32
}

// H264AccessUnits 把 Annex-B 的 H.264 码流切成接入单元：每个单元以带 slice 的 NAL 结束，
// 前面的 SPS、PPS、SEI 等跟在同一个单元里。素材要求每帧一个 slice（ffmpeg 默认输出）。
func H264AccessUnits(data []byte) [][]byte {
	var units [][]byte
	start, last := 0, 0
	nals := splitNALs(data)
	for _, n := range nals {
		last = n.end
		if t := data[n.header] & 0x1F; t == 1 || t == 5 {
			units = append(units, data[start:last])
			start = last
		}
	}
	return units
}

// nalRange 是一个 NAL 在码流里的位置：header 是 NAL 头的下标，end 是这个 NAL 末尾（下一个起始码之前）。
type nalRange struct{ header, end int }

// splitNALs 找出码流里所有 NAL 的位置。
func splitNALs(d []byte) []nalRange {
	var heads []int
	for i := 0; i+3 < len(d); i++ {
		if d[i] == 0 && d[i+1] == 0 && d[i+2] == 1 {
			heads = append(heads, i+3)
			i += 2
		}
	}
	out := make([]nalRange, 0, len(heads))
	for k, h := range heads {
		end := len(d)
		if k+1 < len(heads) {
			end = heads[k+1] - 3 // 四字节起始码前面多出来的 0 属于下一个单元
			for end > h && d[end-1] == 0 {
				end--
			}
		}
		out = append(out, nalRange{header: h, end: end})
	}
	return out
}

// PSRTP 把接入单元打成 PS，每个单元一个时间戳，再切成 RTP 包，最后一个包带 marker。
func PSRTP(units [][]byte, o Options) ([][]byte, error) {
	o = fill(o)
	m := mpegps.NewMuxer()
	sid, err := m.AddStream(mpegps.StreamH264)
	if err != nil {
		return nil, err
	}
	var pkts [][]byte
	seq := o.StartSeq
	for i, u := range units {
		flags := 0
		if hasIDR(u) {
			flags = mpegps.FlagIDR
		}
		stamp := uint32(i*clock/o.FPS) + o.BaseStamp
		ps, err := m.Input(sid, flags, int64(stamp), int64(stamp), u)
		if err != nil {
			return nil, err
		}
		for off := 0; off < len(ps); off += o.MTU {
			end := min(off+o.MTU, len(ps))
			pkts = append(pkts, rtpPacket(o, seq, stamp, end == len(ps), ps[off:end]))
			seq++
		}
	}
	if len(pkts) == 0 {
		return nil, errors.New("rtptest: 没有生成任何包")
	}
	return pkts, nil
}

// fill 给没有设置的参数补默认值。
func fill(o Options) Options {
	if o.PT == 0 {
		o.PT = DefaultPT
	}
	if o.MTU <= 0 {
		o.MTU = DefaultMTU
	}
	if o.FPS <= 0 {
		o.FPS = 25
	}
	return o
}

// hasIDR 判断接入单元里有没有 IDR 的 NAL（类型 5）。
func hasIDR(u []byte) bool {
	for _, n := range splitNALs(u) {
		if u[n.header]&0x1F == 5 {
			return true
		}
	}
	return false
}

// rtpPacket 组一个 RTP 包：版本 2，没有扩展、CSRC 和填充。
func rtpPacket(o Options, seq uint16, stamp uint32, marker bool, payload []byte) []byte {
	b := make([]byte, 12+len(payload))
	b[0] = 0x80
	b[1] = o.PT
	if marker {
		b[1] |= 0x80
	}
	binary.BigEndian.PutUint16(b[2:], seq)
	binary.BigEndian.PutUint32(b[4:], stamp)
	binary.BigEndian.PutUint32(b[8:], o.SSRC)
	copy(b[12:], payload)
	return b
}

// TCPFrame 给 RTP 包加上 2 字节大端长度前缀（RTP over TCP 的 GB28181 格式）。
func TCPFrame(pkt []byte) []byte {
	return append([]byte{byte(len(pkt) >> 8), byte(len(pkt))}, pkt...)
}
