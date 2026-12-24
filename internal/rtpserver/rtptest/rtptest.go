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
	// aacSamples 是测试素材中每个 AAC 帧的采样数，按采样率换算到 PS 时间戳。
	aacSamples = 1024
	// clock 是 PS 流的时间戳基准时钟（90kHz）。
	clock = 90000
	// msPerSecond 用来把音频帧间隔（毫秒）换算成 90kHz 的时间戳。
	msPerSecond = 1000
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
	// VideoStream 为 0 时使用 H.264；H.265 测试素材显式传 StreamH265。
	VideoStream int
	// Audio 不为空时，在视频帧之间交织一路音频帧。
	Audio *Audio
}

// Audio 描述交织进 PS 的音频：流类型（比如 mpegps.StreamG711A）、每帧字节数、帧间隔和填充的样本值。
// 每个音频帧单独占一个 PES，时间戳按帧间隔累加；样本值固定，所以同样的参数永远生成同样的字节。
// Count 只在没有视频单元（纯音频流）时使用，表示生成多少个音频帧。
type Audio struct {
	Stream     int
	FrameBytes int
	IntervalMs int
	Fill       byte
	Count      int
	// ADTS 非空时循环使用真实 AAC 帧，时间戳按采样率计算，避免毫秒取整造成音画漂移。
	ADTS       [][]byte
	SampleRate int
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

// H265AccessUnits 与 H264AccessUnits 一样用于每帧单 slice 的测试素材。
func H265AccessUnits(data []byte) [][]byte {
	var units [][]byte
	start := 0
	for _, n := range splitNALs(data) {
		if n.end-n.header >= 3 && data[n.header]>>1&0x3f < 32 && data[n.header+2]&0x80 != 0 {
			units = append(units, data[start:n.end])
			start = n.end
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

// psPacketizer 把一路一路送进来的帧打成 PS，再按 MTU 切成连续序号的 RTP 包。
type psPacketizer struct {
	o    Options
	mux  *mpegps.Muxer
	pkts [][]byte
	seq  uint16
}

// push 把一帧数据打成 PS 并切成 RTP 包追加到结果里，每帧最后一个包带 marker。
func (p *psPacketizer) push(sid, flags int, stamp uint32, data []byte) error {
	ps, err := p.mux.Input(sid, flags, int64(stamp), int64(stamp), data)
	if err != nil {
		return err
	}
	for off := 0; off < len(ps); off += p.o.MTU {
		end := min(off+p.o.MTU, len(ps))
		p.pkts = append(p.pkts, rtpPacket(p.o, p.seq, stamp, end == len(ps), ps[off:end]))
		p.seq++
	}
	return nil
}

// PSRTP 把接入单元打成 PS，每个单元一个时间戳，再切成 RTP 包，最后一个包带 marker。
// 带音频时，时间戳不晚于某个视频帧的音频帧排在这个视频帧前面送出，整体按时间戳递增。
// 允许超长：音视频按同一时钟交错封包，序号和时间戳必须在同一循环里推进。
func PSRTP(units [][]byte, o Options) ([][]byte, error) {
	o = fill(o)
	m := mpegps.NewMuxer()
	vid, err := m.AddStream(o.VideoStream)
	if err != nil {
		return nil, err
	}
	aid := -1
	if o.Audio != nil {
		if len(o.Audio.ADTS) > 0 && o.Audio.SampleRate <= 0 {
			return nil, errors.New("rtptest: AAC 采样率必须为正数")
		}
		if aid, err = m.AddStream(o.Audio.Stream); err != nil {
			return nil, err
		}
	}
	p := &psPacketizer{o: o, mux: m, seq: o.StartSeq}
	nextAudio := 0
	for i, u := range units {
		stamp := uint32(i*clock/o.FPS) + o.BaseStamp
		for aid >= 0 && audioStamp(o, nextAudio) <= stamp {
			if err := p.push(aid, 0, audioStamp(o, nextAudio), audioFrame(o.Audio, nextAudio)); err != nil {
				return nil, err
			}
			nextAudio++
		}
		flags := 0
		if hasIDR(u, o.VideoStream) {
			flags = mpegps.FlagIDR
		}
		if err := p.push(vid, flags, stamp, u); err != nil {
			return nil, err
		}
	}
	if err := p.pushAudioOnly(aid, len(units)); err != nil {
		return nil, err
	}
	if len(p.pkts) == 0 {
		return nil, errors.New("rtptest: 没有生成任何包")
	}
	return p.pkts, nil
}

// pushAudioOnly 在没有视频单元的纯音频流里生成 Audio.Count 个音频帧；有视频时什么也不做。
func (p *psPacketizer) pushAudioOnly(aid, videoUnits int) error {
	if aid < 0 || videoUnits > 0 {
		return nil
	}
	for n := range p.o.Audio.Count {
		if err := p.push(aid, 0, audioStamp(p.o, n), audioFrame(p.o.Audio, n)); err != nil {
			return err
		}
	}
	return nil
}

// audioStamp 返回第 n 个音频帧的时间戳（90kHz）。
func audioStamp(o Options, n int) uint32 {
	if len(o.Audio.ADTS) > 0 {
		return uint32(int64(n)*aacSamples*clock/int64(o.Audio.SampleRate)) + o.BaseStamp
	}
	return uint32(n*o.Audio.IntervalMs*(clock/msPerSecond)) + o.BaseStamp
}

// audioFrame 优先取真实音频，只有验证封包结构时才需要填充值。
func audioFrame(a *Audio, n int) []byte {
	if len(a.ADTS) > 0 {
		return a.ADTS[n%len(a.ADTS)]
	}
	b := make([]byte, a.FrameBytes)
	for i := range b {
		b[i] = a.Fill
	}
	return b
}

// fill 给没有设置的参数补默认值。
func fill(o Options) Options {
	if o.VideoStream == 0 {
		o.VideoStream = mpegps.StreamH264
	}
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
func hasIDR(u []byte, codec int) bool {
	for _, n := range splitNALs(u) {
		if codec == mpegps.StreamH265 {
			if typ := u[n.header] >> 1 & 0x3f; typ >= 16 && typ <= 21 {
				return true
			}
			continue
		}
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

// AudioTracks 把相同帧间隔的多路定长音频交织到同一个 PS，保留各路的样本值以便检查串轨。
// 每个时刻依次封装所有轨道，时间和空间都与生成的总字节数成正比。
func AudioTracks(o Options, tracks []Audio, count int) ([][]byte, error) {
	p := &psPacketizer{o: fill(o), mux: mpegps.NewMuxer(), seq: o.StartSeq}
	ids := make([]int, len(tracks))
	for i, a := range tracks {
		id, err := p.mux.AddStream(a.Stream)
		if err != nil {
			return nil, err
		}
		ids[i] = id
	}
	for n := range count {
		for i := range tracks {
			p.o.Audio = &tracks[i]
			if err := p.push(ids[i], 0, audioStamp(p.o, n), audioFrame(p.o.Audio, n)); err != nil {
				return nil, err
			}
		}
	}
	return p.pkts, nil
}
