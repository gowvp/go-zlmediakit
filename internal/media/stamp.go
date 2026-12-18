package media

import (
	"slices"
	"time"
)

// 时间戳修正用到的阈值，数值与官方版 Common/Stamp.cpp 一致。
const (
	// defaultMaxDelta 是 DeltaStamp 默认允许的单次前跳或回退幅度（毫秒）。
	defaultMaxDelta = 300
	// maxCTS 是 pts 与 dts 之差的上限（毫秒），超过就认为是时间戳回环造成的错乱，差值按 0 处理。
	maxCTS = 500
	// syncMaxDiff 是音视频同步时，两路原始 dts 相差小于它（毫秒）才认为起点一致、可以强制对齐。
	syncMaxDiff = 5000
	// syncMaxGap 是强制对齐时，两路相对时间戳允许保留的最大差值（毫秒）。
	syncMaxGap = 300
	// syncForceCount 是某一路累计要求同步的次数超过它，就不再看原始 dts 差值直接对齐。
	syncForceCount = 3
	// maxNtpDeltaMS 是 NtpStamp 把 rtp 时间戳前后变化视为正常抖动的上限（毫秒）。
	maxNtpDeltaMS = 3 * 1000
	// ntpLoopDeltaMS 是判断 rtp 时间戳溢出回环时，离 0 或离 2^32 的距离（毫秒）。
	ntpLoopDeltaMS = 60 * 1000
	// smoothResetMS 是 smoothTicker 每隔多久重新对齐一次系统时间（毫秒），与官方 SmoothTicker 默认值一致。
	smoothResetMS = 10000
)

// DeltaStamp 计算时间戳增量，把回环、大幅前跳、回退折算成「平滑的相对时间戳」。
// 零值不可用，请用 NewDeltaStamp 创建；同一个对象不能被多个 goroutine 同时使用。
type DeltaStamp struct {
	maxDelta  int64
	lastDelta int64
	lastStamp int64
	relative  int64
	// needSync 在时间戳被强制修正（前跳过大或回退）时调用，Stamp 用它统计需要音视频同步的次数。
	needSync func()
}

// NewDeltaStamp 创建增量计算器，默认允许 300 毫秒的前跳或回退。
func NewDeltaStamp() *DeltaStamp {
	return &DeltaStamp{maxDelta: defaultMaxDelta, lastDelta: 1}
}

// Reset 清空状态，下一次输入当作第一次。
func (d *DeltaStamp) Reset() {
	d.lastStamp = 0
	d.relative = 0
	d.lastDelta = 1
}

// SetMaxDelta 设置允许的最大前跳或回退幅度（毫秒）。
func (d *DeltaStamp) SetMaxDelta(ms int64) { d.maxDelta = ms }

// Relative 返回当前累计的相对时间戳。
func (d *DeltaStamp) Relative() int64 { return d.relative }

// RelativeStamp 输入一个绝对时间戳，把增量累加到相对时间戳上并返回。
func (d *DeltaStamp) RelativeStamp(stamp int64, enableRollback bool) int64 {
	d.relative += d.Delta(stamp, enableRollback)
	return d.relative
}

// Delta 计算这个时间戳相对上一个的增量。第一次（上一个为 0）增量为 0；
// 前跳超过 maxDelta、或者回退过多（以及不允许回退）时，沿用上一次的增量，相当于强制加一帧的间隔。
// 这样设计是为了在网络抖动、时间戳回环时仍然得到单调平滑的时间轴，和官方版逐值一致。
func (d *DeltaStamp) Delta(stamp int64, enableRollback bool) int64 {
	if d.lastStamp == 0 {
		if stamp != 0 {
			d.lastStamp = stamp
		}
		return 0
	}
	ret := stamp - d.lastStamp
	if ret >= 0 {
		d.lastStamp = stamp
		if ret > d.maxDelta {
			d.markSync()
			return d.lastDelta
		}
		d.lastDelta = ret
		return ret
	}
	d.lastStamp = stamp
	if !enableRollback || -ret > d.maxDelta {
		d.markSync()
		return d.lastDelta
	}
	return ret
}

// markSync 通知持有者这次时间戳被强制修正过。
func (d *DeltaStamp) markSync() {
	if d.needSync != nil {
		d.needSync()
	}
}

// Stamp 在 DeltaStamp 的基础上增加：限制 dts 回退、pts 与 dts 的差值处理、音频向视频同步、回放模式。
// 零值不可用，请用 NewStamp 创建；同一个对象（以及互相同步的两个对象）不能被多个 goroutine 同时使用。
type Stamp struct {
	DeltaStamp
	playback       bool
	needSync       int
	enableRollback bool
	relative       int64
	lastDtsIn      int64
	lastDtsOut     int64
	lastPtsOut     int64
	ticker         smoothTicker
	syncMaster     *Stamp
	// clock 返回当前毫秒数，只在「用系统时间生成时间戳」的模式下使用；测试可以替换。
	clock func() int64
}

// NewStamp 创建时间戳修正器，默认不允许时间戳回退。
func NewStamp() *Stamp {
	s := &Stamp{DeltaStamp: *NewDeltaStamp(), clock: nowMillis}
	s.DeltaStamp.needSync = func() { s.needSync++ }
	s.ticker = smoothTicker{resetMS: smoothResetMS, clock: func() int64 { return s.clock() }}
	s.ticker.reset()
	return s
}

// nowMillis 返回墙上时钟的毫秒数。
func nowMillis() int64 { return time.Now().UnixMilli() }

// SetPlayback 设置回放（点播）模式：回放模式下时间戳原样输出，允许回退。
func (s *Stamp) SetPlayback(playback bool) { s.playback = playback }

// EnableRollback 设置是否允许时间戳小幅回退。
func (s *Stamp) EnableRollback(flag bool) { s.enableRollback = flag }

// SyncTo 让本对象（通常是音频）向 other（通常是视频）同步，count 是要求同步的次数。
// 只改音频时间戳，因为改音频时间戳不影响视频的播放速度。
func (s *Stamp) SyncTo(other *Stamp, count int) {
	s.needSync += count
	s.syncMaster = other
}

// Reset 清空状态，下一次输入当作第一次。
func (s *Stamp) Reset() {
	s.DeltaStamp.Reset()
	s.relative = 0
	s.lastDtsIn = 0
	s.lastDtsOut = 0
	s.lastPtsOut = 0
}

// SetRelativeStamp 重设相对时间戳，用于 seek。
func (s *Stamp) SetRelativeStamp(v int64) { s.relative = v }

// RelativeStampValue 返回当前相对时间戳（Stamp 自己维护的那一份，不是 DeltaStamp 的）。
func (s *Stamp) RelativeStampValue() int64 { return s.relative }

// Revise 把输入的 dts、pts 折算成相对时间戳并限制 dts 回退。dts 为 0 且 modify 为真时按系统时间生成。
// pts 为 0 时等于 dts。回放模式直接返回；否则 dts 比上一次输出小时，沿用上一次的 dts 和 pts。
func (s *Stamp) Revise(dts, pts int64, modify bool) (dtsOut, ptsOut int64) {
	dtsOut, ptsOut = s.reviseSync(dts, pts, modify)
	if s.playback {
		return dtsOut, ptsOut
	}
	if dtsOut < s.lastDtsOut {
		return s.lastDtsOut, s.lastPtsOut
	}
	s.lastDtsOut = dtsOut
	s.lastPtsOut = ptsOut
	return dtsOut, ptsOut
}

// reviseSync 先算相对时间戳，再在需要时把本对象与同步主对象的时间戳拉齐。
func (s *Stamp) reviseSync(dts, pts int64, modify bool) (int64, int64) {
	dtsOut, ptsOut := s.reviseRelative(dts, pts, modify)
	m := s.syncMaster
	if m == nil || modify || s.playback {
		return dtsOut, ptsOut
	}
	if m.lastDtsIn != 0 && (s.needSync != 0 || m.needSync != 0) {
		if s.alignWith(m) {
			if s.needSync > 0 {
				s.needSync--
			}
			if m.needSync > 0 {
				m.needSync--
			}
		}
	}
	return dtsOut, ptsOut
}

// alignWith 把本对象的相对时间戳与同步主对象 m 对齐：两路原始 dts 相差不大（或同步次数已多）时，
// 相对差值超过 300 毫秒就当作 0；目标值更大（或允许回退）就改本对象，否则让主对象向前走，保证不回退。
// 返回 false 表示对齐前后相对时间戳本来就相同，官方版此时直接返回、不消耗同步次数，这里保持一致。
// 对齐只修改相对时间戳，本次调用返回的 dts 仍是对齐前算出的值，下一帧才体现。
func (s *Stamp) alignWith(m *Stamp) bool {
	diff := s.lastDtsIn - m.lastDtsIn
	if absInt64(diff) >= syncMaxDiff && s.needSync <= syncForceCount {
		return true
	}
	diff = s.relative - m.relative
	if diff > syncMaxGap || diff < -syncMaxGap {
		diff = 0
	}
	target := m.relative + diff
	if target > s.relative || s.enableRollback {
		if s.relative == target {
			return false
		}
		s.relative = target
		return true
	}
	target = s.relative - diff
	if m.relative == target {
		return false
	}
	m.relative = target
	return true
}

// reviseRelative 求相对时间戳：回放模式原样输出；否则 dts 变化时累加增量（或取平滑的系统时间），
// pts 与 dts 差值过大（回环造成的错乱）时当作 0。
func (s *Stamp) reviseRelative(dts, pts int64, modify bool) (int64, int64) {
	if pts == 0 {
		pts = dts
	}
	if s.playback {
		s.relative = dts
		s.lastDtsIn = dts
		return dts, pts
	}
	diff := pts - dts
	if s.lastDtsIn != dts {
		if modify {
			s.relative = s.ticker.elapsed()
		} else {
			s.relative += s.DeltaStamp.Delta(dts, s.enableRollback)
		}
		s.lastDtsIn = dts
	}
	if absInt64(diff) > maxCTS {
		diff = 0
	}
	return s.relative, s.relative + diff
}

// absInt64 返回绝对值。
func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// smoothTicker 生成平滑的毫秒时间戳：用平均增量抹平网络抖动，每 resetMS 毫秒重新对齐一次系统时间。
type smoothTicker struct {
	resetMS   int64
	clock     func() int64
	start     int64
	timeInc   float64
	firstTime int64
	lastTime  int64
	pktCount  int64
}

// reset 把计时起点设为当前时间，并清空平滑状态。
func (t *smoothTicker) reset() {
	t.firstTime = 0
	t.pktCount = 0
	t.start = t.clock()
}

// elapsed 返回自起点以来平滑后的毫秒数。运算的整数、浮点混合方式与官方 SmoothTicker 一致：
// 回退分支全程用浮点，正常分支里 elapse/pktCount 是整数除法，再累加到浮点的 timeInc 上。
func (t *smoothTicker) elapsed() int64 {
	now := t.clock() - t.start
	if t.firstTime == 0 {
		if now < t.lastTime {
			last := float64(t.lastTime) - t.timeInc
			t.pktCount++
			t.timeInc += (float64(now) - last) / float64(t.pktCount) / 3
			ret := int64(last + t.timeInc)
			t.lastTime = ret
			return ret
		}
		t.firstTime = now
		t.lastTime = now
		t.pktCount = 0
		t.timeInc = 0
		return now
	}
	elapse := now - t.firstTime
	t.pktCount++
	t.timeInc += float64(elapse / t.pktCount)
	ret := t.firstTime + int64(t.timeInc)
	if elapse > t.resetMS {
		t.firstTime = 0
	}
	t.lastTime = ret
	return ret
}

// DtsGenerator 在只有 pts 的码流里推算 dts：把 pts 排序，排好序的 pts 就是 dts，再补上排序造成的偏移。
// 零值可用；同一个对象不能被多个 goroutine 同时使用。
type DtsGenerator struct {
	dtsPtsOffset      uint64
	lastDts           uint64
	lastPts           uint64
	lastMaxPts        uint64
	framesSinceMaxPts int
	sorterMax         int
	countSorterMax    int
	sorter            []uint64
}

// Dts 输入一帧的 pts，返回 dts 以及是否已经能确定 dts。还不能确定（排序队列没满，不知道有没有 B 帧）时
// 返回 dts 等于 pts、ok 为假，开头有 B 帧的流可能因此出现几帧回退，和官方一致。
func (g *DtsGenerator) Dts(pts uint64) (dts uint64, ok bool) {
	if pts == g.lastPts {
		if g.lastDts != 0 {
			dts, ok = g.lastDts, true
		}
	} else if dts, ok = g.compute(pts); ok {
		g.lastDts = dts
	}
	if !ok {
		dts = pts
	}
	g.lastPts = pts
	return dts, ok
}

// compute 是排序算法本体：先统计两个 P 帧之间的 B 帧个数得到排序队列长度，再用队列里最小的 pts 加偏移当 dts。
func (g *DtsGenerator) compute(pts uint64) (uint64, bool) {
	if g.sorterMax == 1 {
		return pts, true
	}
	if g.sorterMax == 0 {
		g.learnSorterSize(pts)
	}
	i, _ := slices.BinarySearch(g.sorter, pts)
	if i == len(g.sorter) || g.sorter[i] != pts {
		g.sorter = slices.Insert(g.sorter, i, pts)
	}
	if g.sorterMax > 1 && len(g.sorter) > g.sorterMax {
		dts := g.sorter[0] + g.dtsPtsOffset
		if dts > pts {
			dts = pts
		}
		g.sorter = g.sorter[1:]
		return dts, true
	}
	return 0, false
}

// learnSorterSize 通过 pts 是否超过历史最大值判断这一帧是 P 帧还是 B 帧，统计出 B 帧个数后固定排序队列长度。
func (g *DtsGenerator) learnSorterSize(pts uint64) {
	if pts > g.lastMaxPts {
		if g.framesSinceMaxPts != 0 {
			first := g.countSorterMax == 0
			g.countSorterMax++
			if !first {
				g.sorterMax = g.framesSinceMaxPts
				g.dtsPtsOffset = (pts - g.lastMaxPts) / 2
			}
		}
		g.framesSinceMaxPts = 0
		g.lastMaxPts = pts
	}
	g.framesSinceMaxPts++
}

// NtpStamp 把 RTP 时间戳折算成 NTP 毫秒时间：RTCP SR 给出一对基准，之后按采样率推算，
// 并处理乱序、回环和异常大幅跳变。零值可用；同一个对象不能被多个 goroutine 同时使用。
type NtpStamp struct {
	lastRTP   uint32
	lastNtpUS uint64
	// clock 返回当前微秒数，只在还没收到任何 SR 时用来取初值；测试可以替换。
	clock func() uint64
}

// SetNtpStamp 记录一个 SR 里的 (rtp, ntp 毫秒) 基准；任何一个为 0 的无效 SR 直接忽略（有些 RTSP 服务器一直发 0）。
func (n *NtpStamp) SetNtpStamp(rtp uint32, ntpMS uint64) {
	if ntpMS == 0 || rtp == 0 {
		return
	}
	n.lastRTP = rtp
	n.lastNtpUS = ntpMS * 1000
}

// NtpStamp 返回 rtp 对应的 NTP 毫秒时间。sampleRate 是采样率（Hz）。
func (n *NtpStamp) NtpStamp(rtp, sampleRate uint32) uint64 {
	if rtp == n.lastRTP {
		return n.lastNtpUS / 1000
	}
	return n.ntpUS(rtp, sampleRate) / 1000
}

// ntpUS 在没有基准时用本地时间做基准，然后按 rtp 与基准的差值推算微秒时间。
func (n *NtpStamp) ntpUS(rtp, rate uint32) uint64 {
	if n.lastNtpUS == 0 {
		now := uint64(time.Now().UnixMicro())
		if n.clock != nil {
			now = n.clock()
		}
		n.lastRTP, n.lastNtpUS = rtp, now
	}
	if rtp >= n.lastRTP {
		return n.forward(rtp, rate)
	}
	return n.backward(rtp, rate)
}

// diffUS 把 rtp 时间戳差值换成微秒。官方版用 float 做除法再截断，这里保持同样的运算顺序，避免舍入不同。
func diffUS(delta uint32, rate uint32) int64 {
	return int64(float32(delta) / (float32(rate) / 1000000.0))
}

// ntpLoopHz 把「溢出判断距离」从毫秒换成 rtp 时间戳个数。官方版里 60000 * 采样率 / 1000 是 32 位无符号乘法，
// 采样率超过 71582 Hz（比如 90000）时乘积会回绕，这里照样回绕，否则溢出判断的边界会和官方不同。
func ntpLoopHz(rate uint32) uint64 { return uint64(uint32(ntpLoopDeltaMS) * rate / 1000) }

// forward 处理 rtp 比基准大的情况：正常增长、溢出加乱序、或者无法解释的大幅跳变（保持上一次的值）。
func (n *NtpStamp) forward(rtp, rate uint32) uint64 {
	diff := diffUS(rtp-n.lastRTP, rate)
	if diff < maxNtpDeltaMS*1000 {
		n.lastRTP = rtp
		n.lastNtpUS += uint64(diff)
		return n.lastNtpUS
	}
	loop := ntpLoopHz(rate)
	if uint64(n.lastRTP) < loop && uint64(rtp) > uint64(^uint32(0))-loop {
		maxUS := uint64(^uint32(0)) * 1000000 / uint64(rate)
		return n.lastNtpUS + uint64(diff) - maxUS
	}
	n.lastRTP = rtp
	return n.lastNtpUS
}

// backward 处理 rtp 比基准小的情况：小幅回退说明乱序；回环溢出则更新基准；其他保持上一次的值。
func (n *NtpStamp) backward(rtp, rate uint32) uint64 {
	diff := diffUS(n.lastRTP-rtp, rate)
	if diff < maxNtpDeltaMS*1000 {
		return n.lastNtpUS - uint64(diff)
	}
	loop := ntpLoopHz(rate)
	if uint64(rtp) < loop && uint64(n.lastRTP) > uint64(^uint32(0))-loop {
		maxUS := uint64(^uint32(0)) * 1000000 / uint64(rate)
		n.lastRTP = rtp
		n.lastNtpUS += maxUS - uint64(diff)
		return n.lastNtpUS
	}
	n.lastRTP = rtp
	return n.lastNtpUS
}
