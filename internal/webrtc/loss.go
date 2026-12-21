package webrtc

import (
	"sync"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// lossStats 记录 WebRTC 推流每类轨道（音频、视频）的收包统计，给 getMediaInfo 返回区间丢包率。
// 读取协程写入、接口协程读取，所以用互斥锁保护；同一类轨道只统计第一个出现的 SSRC，
// 避免多层推流（simulcast）把不同 SSRC 的序号混在一起算出假的丢包。
type lossStats struct {
	mu     sync.Mutex
	tracks map[media.TrackType]*lossTrack
}

// lossTrack 把同一个 SSRC 的实时统计和注册时的首帧快照放在一起，避免异步通知让查询区间倒退。
type lossTrack struct {
	ssrc                  uint32
	recv                  *rtp.RecvContext
	expected, lost        uint64
	first, frame, queried bool
}

// newLossStats 创建空的统计表。统计对象在推流会话开始时创建，重连是新会话，所以统计自然从零开始。
func newLossStats() *lossStats {
	return &lossStats{tracks: make(map[media.TrackType]*lossTrack)}
}

// onPacket 在报文通过校验、进入排序之前调用，记录一个收到的包。
// 放在排序之前是因为丢包要看原始到达情况，排序器等不到的包不会再输出。
func (l *lossStats) onPacket(kind media.TrackType, p *rtp.Packet) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	reg := l.tracks[kind]
	if reg == nil {
		reg = &lossTrack{ssrc: p.SSRC(), recv: rtp.NewRecvContext(nil)}
		l.tracks[kind] = reg
	} else if reg.ssrc != p.SSRC() {
		return
	}
	r := reg.recv
	r.OnRTP(p.Seq(), p.Stamp(), p.NtpStamp, p.SampleRate, len(p.RTP()))
	// RTP 的标志位指示视频帧结束。保存首帧边界，防止异步通知读到后续帧的缺口。
	if reg.expected == 0 && p.Mark() {
		reg.expected, reg.lost = r.Expected(), r.Lost()
		// TS 在参数集齐备时就能登记。首帧稍后到达时补齐区间边界，已经查询过的区间不能回退。
		if reg.frame && !reg.queried {
			r.SetIntervalBase(reg.expected, int64(reg.lost))
		}
	}
}

// rate 返回某类轨道最近一个统计区间的丢包率（百分数），并开始下一个区间。
// 区间内没有应收的包时返回 -1，和官方一致；官方先用整数算百分比再转成浮点数，这里照做。
func (l *lossStats) rate(kind media.TrackType) float32 {
	if l == nil {
		return -1
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	reg := l.tracks[kind]
	if reg == nil {
		return -1
	}
	reg.queried = true
	r := reg.recv
	expected := r.ExpectedInterval()
	if expected == 0 {
		return -1
	}
	return float32(r.LostInterval() * 100 / expected)
}

// registRate 按官方金样的两个阶段消费区间。首包阶段 RTSP 优先于 fMP4，首帧阶段 RTMP 优先于 TS。
// 每个阶段只有第一个未被过滤的通知能读到新样本，异步通知倒序到达时仍按该顺序计算。
func (l *lossStats) registRate(kind media.TrackType, schema, first, frame string) float32 {
	if l == nil {
		return -1
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	reg := l.tracks[kind]
	if reg == nil || reg.queried {
		return -1
	}
	var expected, lost uint64
	if first != "" {
		expected = 1
	}
	if first == media.SchemaRTSP {
		lost = 1
	}
	if schema == first && !reg.first {
		reg.first = true
		if !reg.frame {
			reg.recv.SetIntervalBase(expected, int64(lost))
		}
		return float32(lost * 100)
	}
	if schema != frame || reg.frame {
		return -1
	}
	reg.frame = true
	end, missing := reg.expected, reg.lost
	if end == 0 {
		end, missing = reg.recv.Expected(), reg.recv.Lost()
	}
	reg.recv.SetIntervalBase(end, int64(missing))
	if end <= expected {
		return -1
	}
	return float32((max(missing, lost) - lost) * 100 / (end - expected))
}
