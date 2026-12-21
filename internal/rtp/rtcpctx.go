package rtp

import (
	"encoding/binary"
	"math/big"
	"slices"
	"time"
)

const (
	// maxSentSR 是发送端记住的最近 SR 数量上限：新记录让数量达到这个值时，删掉 LSR 最小的一条，
	// 所以实际最多保留 4 条，和官方一致。
	maxSentSR = 5
	// seqWrapHigh、seqWrapLow 是判断序号回环的阈值：上一个序号大于 0xFF00 且这一个小于 0xFF。
	seqWrapHigh = 0xFF00
	seqWrapLow  = 0xFF
	// seqWrapGuard 是两次回环之间至少要隔开的包数，防止乱序造成重复计数。
	seqWrapGuard = 0x1FFF
	// jitterGain 是抖动平滑系数 1/16（RFC 3550）。
	jitterGain = 16.0
)

// counters 是收发两端共有的统计：包数、字节数和最后一个包的时间戳。
type counters struct {
	bytes, packets uint64
	lastRTPStamp   uint32
	lastNtpStampMS uint64
	clock          func() time.Time
}

// nowMS 返回当前时间的 Unix 毫秒数。
func (c *counters) nowMS() uint64 { return uint64(c.clock().UnixMilli()) }

// add 记录一个 RTP 包。
func (c *counters) add(stamp uint32, ntpMS uint64, n int) {
	c.packets++
	c.bytes += uint64(n)
	c.lastRTPStamp = stamp
	c.lastNtpStampMS = ntpMS
}

// Bytes 返回累计字节数。
func (c *counters) Bytes() uint64 { return c.bytes }

// Packets 返回累计包数。
func (c *counters) Packets() uint64 { return c.packets }

// LastRTPStamp 返回最后一个包的 RTP 时间戳。
func (c *counters) LastRTPStamp() uint32 { return c.lastRTPStamp }

// LastNtpStampMS 返回最后一个包的 NTP 毫秒时间戳。
func (c *counters) LastNtpStampMS() uint64 { return c.lastNtpStampMS }

// dlsrOf 把毫秒延迟换算成 1/65536 秒单位。官方用 float 运算，这里保持同样的精度。
func dlsrOf(delayMS uint64) uint32 {
	f := float32(delayMS) / 1000.0
	return uint32(f * 65536)
}

// lsrOf 取 NTP 时间戳的中间 32 位（秒的低 16 位加小数的高 16 位），即 RTCP 的 LSR 字段。
func lsrOf(msw, lsw uint32) uint32 { return (msw&0xFFFF)<<16 | (lsw>>16)&0xFFFF }

// SendContext 是 RTP 发送端的 RTCP 统计：生成 SR，根据收到的 RR 算往返时延，应答 XR 的 DLRR。
// 只能由一个 goroutine 使用。
type SendContext struct {
	counters
	rtt map[uint32]uint32
	// sentSR 记录最近发出的 SR：LSR 到发送时刻（毫秒）。
	sentSR map[uint32]uint64
	// xrRRTRStamp、xrRRTRLast 记录收到 XR RRTR 的时刻和它的中间 32 位 NTP。
	xrRRTRStamp map[uint32]uint64
	xrRRTRLast  map[uint32]uint32
}

// NewSendContext 创建发送端统计；clock 为 nil 时用系统时钟。
func NewSendContext(clock func() time.Time) *SendContext {
	if clock == nil {
		clock = time.Now
	}
	return &SendContext{
		counters:    counters{clock: clock},
		rtt:         map[uint32]uint32{},
		sentSR:      map[uint32]uint64{},
		xrRRTRStamp: map[uint32]uint64{},
		xrRRTRLast:  map[uint32]uint32{},
	}
}

// OnRTP 记录发出的一个 RTP 包。
func (s *SendContext) OnRTP(stamp uint32, ntpMS uint64, n int) { s.add(stamp, ntpMS, n) }

// OnRTCP 处理收到的 RTCP：RR 用来算往返时延，XR RRTR 记录下来供 DLRR 应答用。
func (s *SendContext) OnRTCP(p *RTCPPacket) {
	switch p.PT {
	case RTCPTypeRR:
		for _, it := range p.Items {
			s.updateRTT(it)
		}
	case RTCPTypeXR:
		if p.XRBlockType == XRBlockRRTR {
			s.xrRRTRLast[p.SSRC] = lsrOf(p.NtpMSW, p.NtpLSW)
			s.xrRRTRStamp[p.SSRC] = s.nowMS()
		}
	}
}

// updateRTT 用一个报告块更新往返时延：现在减去发出对应 SR 的时刻，再减去对端的处理延迟；结果为负时忽略。
func (s *SendContext) updateRTT(it ReportItem) {
	if it.LastSR == 0 {
		return
	}
	sent, ok := s.sentSR[it.LastSR]
	if !ok {
		return
	}
	delayMS := uint64(it.DelaySinceLastSR) * 1000 / 65536
	// 官方把 64 位差值转成 int，这里同样截成 32 位有符号数。
	if rtt := int32(uint32(s.nowMS() - sent - delayMS)); rtt >= 0 {
		s.rtt[it.SSRC] = uint32(rtt)
	}
}

// RTT 返回某个 SSRC 的往返时延（毫秒），没有数据时为 0。
func (s *SendContext) RTT(ssrc uint32) uint32 { return s.rtt[ssrc] }

// CreateSR 生成发送者报告（不带接收报告块），并记录下来用于之后算往返时延。
func (s *SendContext) CreateSR(rtcpSSRC uint32) []byte {
	b := rtcpHeader(RTCPTypeSR, 0, srMinSize)
	binary.BigEndian.PutUint32(b[4:], rtcpSSRC)
	setNtp(b[8:], s.lastNtpStampMS)
	binary.BigEndian.PutUint32(b[16:], s.lastRTPStamp)
	binary.BigEndian.PutUint32(b[20:], uint32(s.packets))
	binary.BigEndian.PutUint32(b[24:], uint32(s.bytes))

	lsr := lsrOf(binary.BigEndian.Uint32(b[8:]), binary.BigEndian.Uint32(b[12:]))
	s.sentSR[lsr] = s.nowMS()
	if len(s.sentSR) >= maxSentSR {
		keys := make([]uint32, 0, len(s.sentSR))
		for k := range s.sentSR {
			keys = append(keys, k)
		}
		delete(s.sentSR, slices.Min(keys))
	}
	return b
}

// CreateXRDLRR 生成 XR DLRR 应答：lrr 是收到对端 RRTR 时的中间 32 位 NTP，dlrr 是从收到到现在的延迟。
// 没收到过这个 SSRC 的 RRTR 时对应字段为 0。
func (s *SendContext) CreateXRDLRR(rtcpSSRC, rtpSSRC uint32) []byte {
	b := rtcpHeader(RTCPTypeXR, 0, xrCommonHeaderSize+dlrrItemSize)
	binary.BigEndian.PutUint32(b[4:], rtcpSSRC)
	b[8] = XRBlockDLRR
	binary.BigEndian.PutUint16(b[10:], 3)
	binary.BigEndian.PutUint32(b[12:], rtpSSRC)
	if last, ok := s.xrRRTRLast[rtpSSRC]; ok {
		binary.BigEndian.PutUint32(b[16:], last)
	}
	if at, ok := s.xrRRTRStamp[rtpSSRC]; ok {
		binary.BigEndian.PutUint32(b[20:], dlsrOf(s.nowMS()-at))
	}
	return b
}

// RecvContext 是 RTP 接收端的 RTCP 统计：丢包、抖动、序号回环，生成 RR。只能由一个 goroutine 使用。
type RecvContext struct {
	counters
	jitter           float64
	seqBase          uint16
	seqMax           uint16
	seqCycles        uint16
	lastCyclePackets uint64
	lastRTPSeq       uint16
	lastRTPSysStamp  uint64
	lastLost         int64
	lastExpected     uint64
	rrLastLost       int64
	rrLastExpected   int64
	lastSRLSR        uint32
	lastSRSysStamp   uint64
}

// NewRecvContext 创建接收端统计；clock 为 nil 时用系统时钟。
func NewRecvContext(clock func() time.Time) *RecvContext {
	if clock == nil {
		clock = time.Now
	}
	return &RecvContext{counters: counters{clock: clock}}
}

// OnRTP 记录收到的一个 RTP 包，更新抖动、序号范围和回环次数。
func (r *RecvContext) OnRTP(seq uint16, stamp uint32, ntpMS uint64, sampleRate uint32, n int) {
	sys := r.nowMS()
	r.updateJitter(sys, stamp, sampleRate)
	r.updateSeq(seq)
	r.lastRTPSeq = seq
	r.lastRTPSysStamp = sys
	r.add(stamp, ntpMS, n)
}

// updateJitter 按 RFC 3550 更新抖动（单位是采样次数）：到达间隔与时间戳间隔之差的绝对值，做 1/16 平滑。
func (r *RecvContext) updateJitter(sys uint64, stamp, sampleRate uint32) {
	if r.lastRTPSysStamp == 0 {
		r.jitter = 0
		return
	}
	diff := float64(int64(sys)-int64(r.lastRTPSysStamp))*(float64(sampleRate)/1000.0) - float64(int64(stamp)-int64(r.lastRTPStamp))
	if diff < 0 {
		diff = -diff
	}
	r.jitter += (diff - r.jitter) / jitterGain
}

// updateSeq 维护序号基准、最大值和回环次数。
func (r *RecvContext) updateSeq(seq uint16) {
	if r.lastRTPSeq > seqWrapHigh && seq < seqWrapLow && (r.seqCycles == 0 || r.packets-r.lastCyclePackets > seqWrapGuard) {
		r.seqCycles++
		r.lastCyclePackets = r.packets
		r.seqMax = seq
	} else if seq > r.seqMax {
		r.seqMax = seq
	}
	if r.seqBase == 0 {
		r.seqBase = seq
	} else if r.seqCycles == 0 && seq < r.seqBase {
		r.seqBase = seq
	}
}

// OnRTCP 处理收到的 RTCP：SR 记录 LSR 和收到的时刻，用于 RR 里的 LSR、DLSR 字段。
func (r *RecvContext) OnRTCP(p *RTCPPacket) {
	if p.PT == RTCPTypeSR {
		r.lastSRLSR = lsrOf(p.NtpMSW, p.NtpLSW)
		r.lastSRSysStamp = r.nowMS()
	}
}

// Expected 返回应该收到的包数。官方用 32 位有符号整数计算再转成无符号，这里保持一致。
func (r *RecvContext) Expected() uint64 {
	v := int32(r.seqCycles)<<16 + int32(r.seqMax) - int32(r.seqBase) + 1
	return uint64(int64(v))
}

// ExpectedInterval 返回自上次调用以来应收到的包数。
func (r *RecvContext) ExpectedInterval() uint64 {
	e := r.Expected()
	ret := e - r.lastExpected
	r.lastExpected = e
	return ret
}

// SetIntervalBase 把区间统计的起点设成「应收 expected 个、累计丢 lost 个」，下次读取区间值时从这里算起。
func (r *RecvContext) SetIntervalBase(expected uint64, lost int64) {
	r.lastExpected, r.lastLost = expected, lost
}

// lostSigned 返回带符号的累计丢包数，重复包会让它变成负数。
func (r *RecvContext) lostSigned() int64 { return int64(r.Expected()) - int64(r.packets) }

// Lost 返回累计丢包数，不会为负。
func (r *RecvContext) Lost() uint64 { return uint64(max(r.lostSigned(), 0)) }

// LostInterval 返回自上次调用以来新增的丢包数；基准保持带符号，避免重复包之后少算。
func (r *RecvContext) LostInterval() uint64 {
	lost := r.lostSigned()
	diff := lost - r.lastLost
	r.lastLost = lost
	return uint64(max(diff, 0))
}

// lossFraction 把区间丢包数换算成 RR 里 8 位的丢包率（丢包数 * 256 / 应收数，最大 255）。
func lossFraction(lostInterval, expectedInterval int64) uint8 {
	if expectedInterval <= 0 || lostInterval <= 0 {
		return 0
	}
	q := new(big.Int).Lsh(big.NewInt(lostInterval), 8)
	q.Div(q, big.NewInt(expectedInterval))
	if !q.IsUint64() {
		return 255
	}
	return uint8(min(q.Uint64(), 255))
}

// CreateRR 生成带一个接收报告块的 RR。还没收到过 RTP 时不报丢包，也不移动区间基准。
func (r *RecvContext) CreateRR(rtcpSSRC, rtpSSRC uint32) []byte {
	b := rtcpHeader(RTCPTypeRR, 1, rrMinSize+reportItemSize)
	binary.BigEndian.PutUint32(b[4:], rtcpSSRC)
	it := b[8:]
	binary.BigEndian.PutUint32(it, rtpSSRC)
	if r.packets > 0 {
		expected := int64(r.Expected())
		lost := r.lostSigned()
		it[4] = lossFraction(lost-r.rrLastLost, expected-r.rrLastExpected)
		r.rrLastExpected, r.rrLastLost = expected, lost
		// 累计丢包数是 24 位有符号数（RFC 3550），取低 24 位。
		it[5], it[6], it[7] = byte(lost>>16), byte(lost>>8), byte(lost)
	}
	binary.BigEndian.PutUint16(it[8:], r.seqCycles)
	binary.BigEndian.PutUint16(it[10:], r.seqMax)
	binary.BigEndian.PutUint32(it[12:], uint32(r.jitter))
	binary.BigEndian.PutUint32(it[16:], r.lastSRLSR)
	if r.lastSRLSR != 0 {
		binary.BigEndian.PutUint32(it[20:], dlsrOf(r.nowMS()-r.lastSRSysStamp))
	}
	return b
}
