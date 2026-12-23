package webrtc

import (
	"encoding/binary"
	"slices"
	"sync"
	"time"
)

const (
	// startReorderWindow 是从轨道第一个 RTP 包到达起，攒包等待迟到的更小序号包的时间。
	// 首批连续发出的包偶发乱序时，乱序的包只相差几十到几百微秒，2 毫秒足够。窗口再长，
	// 首批音视频帧会成批同时放出，音视频的时间戳对齐就会偏离逐包到达的情形，RTSP 晚到的播放端看到的时间戳会错乱。
	startReorderWindow = 2 * time.Millisecond
	// maxStartReorderPackets 是攒包的上限，到了就立刻放出，防止高码率流在窗口内占用过多内存。
	maxStartReorderPackets = 64
	// rtpSeqOffset 和 rtpSeqSize 是 RTP 头里序号字段的位置，序号后面的字段这里不需要。
	rtpSeqOffset = 2
	rtpSeqSize   = 2
	// rtpStampOffset 和 rtpStampSize 是 RTP 头里时间戳字段的位置。
	rtpStampOffset = 4
	rtpStampSize   = 4
)

// startReorder 在轨道开头攒一小段时间的 RTP 包，按序号排好后再交给排序器。
// 排序器把第一个到达的包当作起点，起点之前的包会被当成迟到包丢掉；
// 首批包乱序到达时，最小序号的包（比如 SPS）如果晚于别的包，就会被排序器永久丢弃，流永远等不到参数集。
// 官方版收到的首批包是顺序的，所以这里只在开头做一次整理，之后的包直接透传，乱序交给排序器处理。
// 读取协程和定时器协程都会调用 send，所以用互斥锁保证放出的顺序，并让 send 之间不并发。
type startReorder struct {
	mu           sync.Mutex
	window       time.Duration
	send         func([]byte) error
	fail         func(error)
	pending      [][]byte
	done         bool
	timer        *time.Timer
	firstArrival time.Time
	setNtp       func(uint32, uint64)
}

// newStartReorder 创建开头整理器：send 接收排好的报文，fail 在定时放出时 send 出错时调用，
// setNtp 供放出首包时校正下游的 NTP 基准，消除窗口攒包延迟对复用器时间戳基准的影响。
// 窗口默认取 startReorderWindow；window 字段单独成项，是为了让测试把窗口拉长后手动触发放出，不依赖真实时钟。
func newStartReorder(send func([]byte) error, fail func(error), setNtp func(uint32, uint64)) *startReorder {
	return &startReorder{window: startReorderWindow, send: send, fail: fail, setNtp: setNtp}
}

// Input 接收一个 RTP 包：窗口内先攒起来，窗口结束后直接透传。
// 首包到达时启动窗口定时器，攒满上限就立刻放出。放出过程里 send 的错误原样返回。
func (r *startReorder) Input(raw []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done {
		return r.send(raw)
	}
	r.pending = append(r.pending, slices.Clone(raw))
	if len(r.pending) == 1 {
		r.firstArrival = time.Now()
		r.timer = time.AfterFunc(r.window, r.onTimer)
	}
	if len(r.pending) >= maxStartReorderPackets {
		return r.flushLocked()
	}
	return nil
}

// onTimer 在窗口结束时放出已攒的包；没有读取协程在场，错误交给 fail 处理。
func (r *startReorder) onTimer() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done {
		return
	}
	if err := r.flushLocked(); err != nil {
		r.fail(err)
	}
}

// flushLocked 把已攒的包按相对首包的序号差排序后依次放出，并关闭整理阶段。调用者已持有锁。
// 用首包序号做基准的有符号差排序，序号回环时依然正确；太短没有序号的包按差 0 保持原位。
func (r *startReorder) flushLocked() error {
	r.done = true
	if r.timer != nil {
		r.timer.Stop()
	}
	pending := r.pending
	r.pending = nil
	if len(pending) == 0 {
		return nil
	}
	base := rtpSeq(pending[0])
	slices.SortStableFunc(pending, func(a, b []byte) int {
		return int(int16(rtpSeq(a)-base)) - int(int16(rtpSeq(b)-base))
	})
	if r.setNtp != nil && len(pending) > 0 && !r.firstArrival.IsZero() {
		r.setNtp(rtpStamp(pending[0]), uint64(r.firstArrival.UnixMilli()))
	}
	for _, raw := range pending {
		if err := r.send(raw); err != nil {
			return err
		}
	}
	return nil
}

// Close 停止窗口定时器并丢弃还没放出的包，会话结束时调用。
func (r *startReorder) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.done = true
	r.pending = nil
	if r.timer != nil {
		r.timer.Stop()
	}
}

// rtpSeq 读出 RTP 包的序号；报文太短时返回 0，排序时按原位处理，由下游校验报文。
func rtpSeq(raw []byte) uint16 {
	if len(raw) < rtpSeqOffset+rtpSeqSize {
		return 0
	}
	return binary.BigEndian.Uint16(raw[rtpSeqOffset:])
}

// rtpStamp 读出 RTP 包的时间戳字段；报文太短时返回 0。
func rtpStamp(raw []byte) uint32 {
	if len(raw) < rtpStampOffset+rtpStampSize {
		return 0
	}
	return binary.BigEndian.Uint32(raw[rtpStampOffset:])
}
