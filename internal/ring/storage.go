package ring

import "slices"

// MinSize 是缓存批数上限的下限：调用方给的上限小于它时抬到它，避免缓存小到没有用处。
const MinSize = 32

// Item 是环里的一条数据，Key 标记开启新 GOP 的那一批中的首条数据。
type Item[T any] struct {
	Data T
	Key  bool
	// More 表示同批还有数据，读者可以等到批尾再一次发送。
	More bool
}

// gop 将批次计数和逐包回放数据保存在一起，淘汰整段时只扣掉它占用的批数。
type gop[T any] struct {
	items   []Item[T]
	batches int
}

// storage 是 GOP 缓存：按 GOP 分组保存最近的数据，供新订阅者从最近的关键帧开始收。
// 它不带锁，由 Ring 在自己的锁内访问。
type storage[T any] struct {
	maxSize int      // 缓存总批数上限
	maxGop  int      // 缓存 GOP 个数上限
	size    int      // 当前缓存总批数
	haveIDR bool     // 缓存里是否有过关键帧
	started bool     // 是否收到过关键帧（清缓存也不会复位）
	gops    []gop[T] // 每个元素是一个 GOP；始终至少有一个（可能是空的）当前 GOP
}

// newStorage 创建缓存。maxSize 小于 MinSize 时抬到 MinSize，和官方版一致。
func newStorage[T any](maxSize, maxGop int) *storage[T] {
	s := &storage[T]{maxSize: max(maxSize, MinSize), maxGop: maxGop}
	s.clear()
	return s
}

// write 写入一批数据，规则和官方版 RingStorage 一致：
// 关键帧在当前 GOP 非空时开新 GOP，GOP 个数超限就弹最早的 GOP；
// 清空缓存后还没等到关键帧时，普通帧不缓存（否则新订阅者会从非关键帧开始收）；
// 总批数超限先弹最早的 GOP（至少留一个），还超限就清空全部缓存。
func (s *storage[T]) write(batch []T, key bool) {
	if key {
		s.haveIDR, s.started = true, true
		if s.gops[len(s.gops)-1].batches > 0 {
			s.gops = append(s.gops, gop[T]{})
		}
		if len(s.gops) > s.maxGop {
			s.popFront()
		}
	}
	if !s.haveIDR && s.started {
		return
	}
	last := &s.gops[len(s.gops)-1]
	last.batches++
	for i, data := range batch {
		last.items = append(last.items, Item[T]{Data: data, Key: key && i == 0, More: i+1 < len(batch)})
	}
	s.size++
	if s.size <= s.maxSize {
		return
	}
	for s.size > s.maxSize && len(s.gops) > 1 {
		s.popFront()
	}
	if s.size > s.maxSize {
		s.clear()
	}
}

// popFront 弹出最早的 GOP；弹空后补一个空 GOP，保证始终有当前 GOP 可写。
func (s *storage[T]) popFront() {
	s.size -= s.gops[0].batches
	s.gops = slices.Delete(s.gops, 0, 1)
	if len(s.gops) == 0 {
		s.gops = append(s.gops, gop[T]{})
	}
}

// clear 清空缓存，只留一个空 GOP。started 不复位：清空之后必须等到下一个关键帧才重新缓存。
func (s *storage[T]) clear() {
	s.size = 0
	s.haveIDR = false
	s.gops = []gop[T]{{}}
}

// replay 返回最后 maxGop 个 GOP 里的全部数据（按写入顺序）。
// maxGop 为负数表示全部；为 0 表示一个都不要。
func (s *storage[T]) replay(maxGop int) []Item[T] {
	skip := 0
	if maxGop >= 0 && len(s.gops) > maxGop {
		skip = len(s.gops) - maxGop
	}
	var out []Item[T]
	for _, g := range s.gops[skip:] {
		out = append(out, g.items...)
	}
	return out
}
