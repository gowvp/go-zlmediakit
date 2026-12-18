// Package rtp 实现 RTP 收包排序、RTP 轨道接收校验、RTCP 复合包解析与生成，以及 RTCP 收发统计。
// GB28181 收流、RTSP 和 WebRTC 共用这里的实现，对外行为（乱序容忍度、畸形包的处理、SR/RR 字段）与官方版一致。
// 包里的对象都不带锁：每个对象由一个 goroutine 使用（和官方一样，一路 RTP 流只在一个线程里处理）。
package rtp

import (
	"slices"
	"sort"
	"time"
)

const (
	// seqMax 是 16 位序号的最大值。
	seqMax = 0xFFFF
	// defaultMaxBufferSize 是排序缓存最多保存的包数，和官方默认值一致。
	defaultMaxBufferSize = 1024
	// defaultMaxBufferMS 是排序缓存最长等待的毫秒数：自上次输出起超过这么久就放弃等待缺口。
	defaultMaxBufferMS = 1000
	// defaultMaxDistance 是序号允许的最大跳跃距离。
	defaultMaxDistance = 256
)

// seqItem 是缓存里的一个包。
type seqItem[T any] struct {
	seq uint16
	val T
}

// seqMap 是按序号从小到大排列的缓存，行为对应官方的 std::map<seq, packet>：
// 同一个序号再次插入时保留先到的那个（emplace 不覆盖）。
type seqMap[T any] struct{ items []seqItem[T] }

// find 返回第一个序号不小于 seq 的下标，以及这个下标处的序号是否恰好等于 seq。
func (m *seqMap[T]) find(seq uint16) (int, bool) {
	return slices.BinarySearchFunc(m.items, seq, func(it seqItem[T], s uint16) int {
		return int(it.seq) - int(s)
	})
}

// lowerBound 返回第一个序号不小于 seq 的位置，没有时返回长度。
func (m *seqMap[T]) lowerBound(seq uint16) int {
	return sort.Search(len(m.items), func(i int) bool { return m.items[i].seq >= seq })
}

// emplace 插入一个包，序号已存在时不改动。
func (m *seqMap[T]) emplace(seq uint16, v T) {
	i, ok := m.find(seq)
	if ok {
		return
	}
	m.items = slices.Insert(m.items, i, seqItem[T]{seq: seq, val: v})
}

// Sortor 把乱序到达的 RTP 包按序号整理后输出，规则和官方 PacketSortor 一致：
// 包在 next 序号到达就直接输出并带出后面连续的包；缺口超过窗口（包数、距离或等待时间）就放弃缺口；
// 序号回退但没有回环风险的包先放进预丢弃表，积累到一定数量就认为发送端重置了序号。
// 参数不是并发安全的，调用者保证同一时刻只有一个 goroutine 使用它。
type Sortor[T any] struct {
	started bool
	// maxBufferSize、maxBufferMS、maxDistance 是三个窗口参数。
	maxBufferSize uint64
	maxBufferMS   uint64
	maxDistance   uint64
	// now 返回当前时间，测试里替换成假时钟。
	now func() time.Time
	// lastOutput 记录上次输出（或清空）的时刻，用来判断等待是否超时。
	lastOutput time.Time
	nextSeq    uint16
	cache      seqMap[T]
	dropCache  seqMap[T]
	onSort     func(seq uint16, v T)
}

// NewSortor 创建排序器，onSort 在每个包按序输出时调用；now 为 nil 时用系统时钟。
func NewSortor[T any](onSort func(seq uint16, v T), now func() time.Time) *Sortor[T] {
	if now == nil {
		now = time.Now
	}
	return &Sortor[T]{
		maxBufferSize: defaultMaxBufferSize,
		maxBufferMS:   defaultMaxBufferMS,
		maxDistance:   defaultMaxDistance,
		now:           now,
		lastOutput:    now(),
		onSort:        onSort,
	}
}

// SetParams 设置窗口：缓存最多包数、最长等待毫秒、序号最大跳跃距离。
func (s *Sortor[T]) SetParams(maxBufferSize, maxBufferMS, maxDistance uint64) {
	s.maxBufferSize, s.maxBufferMS, s.maxDistance = maxBufferSize, maxBufferMS, maxDistance
}

// Clear 清空状态：下一个包重新作为起点，缓存全部丢弃。
func (s *Sortor[T]) Clear() {
	s.started = false
	s.lastOutput = s.now()
	s.cache.items = nil
}

// JitterSize 返回排序缓存里等待缺口补上的包数。
func (s *Sortor[T]) JitterSize() int { return len(s.cache.items) }

// elapsedMS 返回距离上次输出过去的毫秒数。
func (s *Sortor[T]) elapsedMS() uint64 {
	return uint64(max(s.now().Sub(s.lastOutput), 0) / time.Millisecond)
}

// Input 输入一个包并按规则排序输出。
func (s *Sortor[T]) Input(seq uint16, v T) {
	if !s.started {
		s.started = true
		s.nextSeq = seq
	}
	if seq == s.nextSeq {
		s.output(seq, v)
		s.flushPacket()
		s.dropCache.items = nil
		return
	}
	if seq < s.nextSeq && !s.mayLooped(s.nextSeq, seq) {
		s.inputRollback(seq, v)
		return
	}
	s.cache.emplace(seq, v)
	if s.needForceFlush(seq) {
		s.forceFlush(s.nextSeq)
	}
}

// inputRollback 处理序号回退且没有回环风险的包：先放进预丢弃表；
// 回退的包太多或等太久，说明发送端重置了序号，把旧缓存强制输出后，用预丢弃表里的包作为新的排序缓存。
func (s *Sortor[T]) inputRollback(seq uint16, v T) {
	s.dropCache.emplace(seq, v)
	if uint64(len(s.dropCache.items)) > s.maxDistance || s.elapsedMS() > s.maxBufferMS {
		s.forceFlush(s.nextSeq)
		s.cache, s.dropCache = s.dropCache, seqMap[T]{}
		s.popAt(0)
	}
}

// Flush 把缓存里剩下的包全部按序输出（缺口直接跳过）并清空缓存。
func (s *Sortor[T]) Flush() {
	if len(s.cache.items) > 0 {
		s.forceFlush(s.nextSeq)
		s.cache.items = nil
	}
}

// distance 返回 seq 与 next 在环上的距离。
func (s *Sortor[T]) distance(seq uint16) uint16 {
	var ret uint16
	if seq > s.nextSeq {
		ret = seq - s.nextSeq
	} else {
		ret = s.nextSeq - seq
	}
	if ret > seqMax>>1 {
		return seqMax - ret
	}
	return ret
}

// needForceFlush 判断缓存是否已经超出窗口。
func (s *Sortor[T]) needForceFlush(seq uint16) bool {
	return uint64(len(s.cache.items)) > s.maxBufferSize || uint64(s.distance(seq)) > s.maxDistance || s.elapsedMS() > s.maxBufferMS
}

// forceFlush 放弃 next 之前的缺口：从缓存里找序号不小于 next 的最近一个当作新的 next 输出，
// 带出后面连续的包，再删掉离 next 太远的包。
func (s *Sortor[T]) forceFlush(next uint16) {
	if len(s.cache.items) == 0 {
		return
	}
	i := s.cache.lowerBound(next)
	if i >= len(s.cache.items) {
		i = 0
	}
	s.popAt(i)
	s.flushPacket()
	s.cache.items = slices.DeleteFunc(s.cache.items, func(it seqItem[T]) bool {
		return uint64(s.distance(it.seq)) > s.maxDistance
	})
}

// mayLooped 判断序号在 last 到 now 之间是否可能发生了回环（用 64 位无符号运算，和官方对 size_t 的写法一致）。
func (s *Sortor[T]) mayLooped(last, now uint16) bool {
	return uint64(last) > uint64(seqMax)-s.maxDistance || uint64(now) < s.maxDistance
}

// flushPacket 把缓存里从 next 开始连续的包依次输出；没有回环风险时先删掉比 next 小的包。
func (s *Sortor[T]) flushPacket() {
	if len(s.cache.items) == 0 {
		return
	}
	i := s.cache.lowerBound(s.nextSeq)
	if !s.mayLooped(s.nextSeq, s.nextSeq) {
		s.cache.items = slices.Delete(s.cache.items, 0, i)
		i = 0
	}
	for i < len(s.cache.items) && s.cache.items[i].seq == s.nextSeq {
		s.popAt(i)
	}
}

// popAt 输出缓存里第 i 个包并把它从缓存删除。
func (s *Sortor[T]) popAt(i int) {
	it := s.cache.items[i]
	s.cache.items = slices.Delete(s.cache.items, i, i+1)
	s.output(it.seq, it.val)
}

// output 把一个包交给回调，并把 next 推进到它的下一个序号。
func (s *Sortor[T]) output(seq uint16, v T) {
	s.nextSeq = seq + 1
	s.onSort(seq, v)
	s.lastOutput = s.now()
}
