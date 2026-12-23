package media

import (
	"math"
	"sync"
	"time"
)

// stampMaxDelta 是相邻两帧 DTS 允许的最大跳变（毫秒），超过就沿用上一次的增量，和官方 Common/Stamp.cpp 的默认值一致。
const stampMaxDelta = 300

// stamp 把原始 DTS 折算成「相对时间」，用来算轨道时长（duration）。
// 只实现官方 Stamp 在 FrameDispatcher 里实际用到的那部分：不回退、不同步、不是回放模式。
type stamp struct {
	lastStamp    int64 // 上一次看到的原始 DTS，0 表示还没有
	lastDelta    int64 // 上一次有效的增量，初始为 1
	relative     int64 // 累计的相对时间
	lastDtsIn    int64 // 上一帧的原始 DTS，用来跳过相同时间戳的帧
	hasLastDelta bool
}

// delta 计算这一帧相对上一帧的增量。第一次（或上一次为 0）不产生增量；
// 向前跳变超过 stampMaxDelta 或者向后回退时沿用上一次的增量，和官方 DeltaStamp::deltaStamp（禁用回退）一致。
func (s *stamp) delta(ts int64) int64 {
	if s.lastStamp == 0 {
		if ts != 0 {
			s.lastStamp = ts
		}
		return 0
	}
	ret := ts - s.lastStamp
	s.lastStamp = ts
	if ret >= 0 {
		if ret > stampMaxDelta {
			return s.lastDelta
		}
		s.lastDelta = ret
		return ret
	}
	return s.lastDelta
}

// revise 处理一帧的时间戳，更新相对时间。PTS 不参与相对时间的计算（官方也只返回 DTS 的相对值）。
func (s *stamp) revise(dts int64) {
	if s.lastDtsIn != dts {
		s.relative += s.delta(dts)
		s.lastDtsIn = dts
	}
}

// trackStats 统计一条轨道收到的帧：帧数、关键帧数、GOP 大小和间隔、时长，
// 规则和官方 FrameDispatcher::doStatistics 一致：配置帧和可丢弃帧不计数。
// 收包协程写、Hook 和查询接口的协程读，所以所有字段都由 mu 保护；读取只能用 snapshot。
type trackStats struct {
	mu          sync.Mutex
	now         func() time.Time
	tickerStart time.Time
	stamp       stamp
	frames      uint64
	lastFrames  uint64
	keyFrames   uint64
	gopSize     int
	gopInterval int
}

// newTrackStats 创建统计器；now 为 nil 时用系统时钟。GOP 间隔的计时从创建时开始。
func newTrackStats(now func() time.Time) *trackStats {
	if now == nil {
		now = time.Now
	}
	return &trackStats{now: now, tickerStart: now(), stamp: stamp{lastDelta: 1}}
}

// record 登记一帧。video 表示是视频帧（只有视频的关键帧才算 GOP 边界）。
func (s *trackStats) record(dts uint64, video, key, config, drop bool) {
	if config || drop {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames++
	s.stamp.revise(int64(dts))
	if key && video {
		s.keyFrames++
		s.gopSize = int(s.frames - s.lastFrames)
		s.gopInterval = int(s.now().Sub(s.tickerStart).Milliseconds())
		s.lastFrames = s.frames
		s.tickerStart = s.now()
	}
}

// statsSnapshot 是某一刻统计的一致副本：各字段来自同一次加锁，不会读到更新到一半的数据。
type statsSnapshot struct {
	frames, keyFrames uint64
	gopSize           int
	gopInterval       int
	duration          int64 // 相对时间（毫秒）
}

// snapshot 在锁内复制当前统计，供查询轨道信息时一次取齐。
func (s *trackStats) snapshot() statsSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return statsSnapshot{frames: s.frames, keyFrames: s.keyFrames, gopSize: s.gopSize, gopInterval: s.gopInterval, duration: s.stamp.relative}
}

// duration 返回相对时间（毫秒）。
func (s *trackStats) duration() int64 {
	return s.snapshot().duration
}

// roundFPS 按官方 dumpTracks 的规则得到 fps：帧率不大于 1 且有 GOP 间隔时，用 GOP 大小和间隔反推，最后四舍五入。
// 官方用 double 做反推再存回 float，这里保持同样的精度路径。
func roundFPS(fps float32, gopSize, gopIntervalMs int) float64 {
	if fps <= 1 && gopIntervalMs != 0 {
		fps = float32(float64(gopSize) * 1000.0 / float64(gopIntervalMs))
	}
	return math.Round(float64(fps))
}
