package ring

import "slices"

// MinSize 是缓存条数上限的下限：调用方给的上限小于它时抬到它，避免缓存小到没有用处。
const MinSize = 32

// Item 是环里的一条数据，Key 表示这条数据是不是关键帧（关键帧开启一个新的 GOP）。
type Item[T any] struct {
	Data T
	Key  bool
}

// storage 是 GOP 缓存：按 GOP 分组保存最近的数据，供新订阅者从最近的关键帧开始收。
// 它不带锁，由 Ring 在自己的锁内访问。
type storage[T any] struct {
	maxSize int         // 缓存总条数上限
	maxGop  int         // 缓存 GOP 个数上限
	size    int         // 当前缓存总条数
	haveIDR bool        // 缓存里是否有过关键帧
	started bool        // 是否收到过关键帧（清缓存也不会复位）
	gops    [][]Item[T] // 每个元素是一个 GOP；始终至少有一个（可能是空的）当前 GOP
}

// newStorage 创建缓存。maxSize 小于 MinSize 时抬到 MinSize，和官方版一致。
func newStorage[T any](maxSize, maxGop int) *storage[T] {
	s := &storage[T]{maxSize: max(maxSize, MinSize), maxGop: maxGop}
	s.clear()
	return s
}

// write 写入一条数据，规则和官方版 RingStorage 一致：
// 关键帧在当前 GOP 非空时开新 GOP，GOP 个数超限就弹最早的 GOP；
// 清空缓存后还没等到关键帧时，普通帧不缓存（否则新订阅者会从非关键帧开始收）；
// 总条数超限先弹最早的 GOP（至少留一个），还超限就清空全部缓存。
func (s *storage[T]) write(it Item[T]) {
	if it.Key {
		s.haveIDR, s.started = true, true
		if len(s.gops[len(s.gops)-1]) > 0 {
			s.gops = append(s.gops, nil)
		}
		if len(s.gops) > s.maxGop {
			s.popFront()
		}
	}
	if !s.haveIDR && s.started {
		return
	}
	last := len(s.gops) - 1
	s.gops[last] = append(s.gops[last], it)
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
	s.size -= len(s.gops[0])
	s.gops = slices.Delete(s.gops, 0, 1)
	if len(s.gops) == 0 {
		s.gops = append(s.gops, nil)
	}
}

// clear 清空缓存，只留一个空 GOP。started 不复位：清空之后必须等到下一个关键帧才重新缓存。
func (s *storage[T]) clear() {
	s.size = 0
	s.haveIDR = false
	s.gops = [][]Item[T]{nil}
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
		out = append(out, g...)
	}
	return out
}
