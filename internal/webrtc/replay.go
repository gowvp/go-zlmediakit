package webrtc

import (
	"context"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// H264 打包和合批各可能暂存一帧，前三幅直接交给发送器才能让首包不多等。
	replayLead = 3
	// Chrome 实播长 GOP 时，集中交付会触发连续 PLI。错开 6 毫秒可让解码跟上，
	// 超长缓存则均分 300 毫秒的等待预算，避免把直播拖慢数秒。
	replayInterval = 6 * time.Millisecond
	replayBudget   = 300 * time.Millisecond
)

// replayPacer 只跟踪本次订阅的历史项，音视频仍沿用原队列、时间戳和顺序。
type replayPacer struct {
	left, index, images int
	stamp               uint64
	step                time.Duration
	next                time.Time
}

// wait 在下一张图像开始前让出发送时间，同一幅的后续切片直接发送。
// 用绝对时间调度，已花在发送和处理反馈上的时间不重复等待。取消和踢人都能中断等待。
func (r *replayPacer) wait(ctx context.Context, kicked <-chan struct{}, f media.Frame) bool {
	if r.left == 0 {
		return true
	}
	r.left--
	if f.Codec != media.CodecH264 || f.TrackIndex() != r.index || !f.Decodable() {
		return true
	}
	stamp := f.PTS
	if stamp == 0 {
		stamp = f.DTS
	}
	if r.images == 0 && !f.IsRandomAccess() || r.images > 0 && stamp == r.stamp {
		return true
	}
	r.stamp = stamp
	r.images++
	if r.images < replayLead {
		return true
	}
	if r.images == replayLead {
		r.step = min(replayInterval, replayBudget/time.Duration(r.left+1))
		r.next = time.Now()
	}
	delay := time.Until(r.next)
	r.next = r.next.Add(r.step)
	if delay <= 0 {
		return true
	}
	select {
	case <-ctx.Done():
		return false
	case <-kicked:
		return false
	case <-time.After(delay):
		return true
	}
}
