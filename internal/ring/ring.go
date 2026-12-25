// Package ring 提供一路流的分发缓冲：写入一次、多个订阅者读取，带以关键帧起始的 GOP 缓存，
// 新订阅者先收到缓存里最近的几个 GOP，再收实时数据。
//
// 写入者永远不会被慢订阅者阻塞：每个订阅者有一个有界队列，队列写满就把这个订阅者踢掉
// （官方版的订阅者队列没有上限，靠会话层的发送超时断开慢客户端，这里的做法对外效果相同）。
// 官方版 RingBuffer 里的 RingDelegate、sendMessage、getInfoList 目前没有调用方，没有实现。
package ring

import (
	"errors"
	"sync"
)

const (
	// DefaultMaxSize 是缓存总批数上限的常用默认值（官方版 RingBuffer 的默认值）。
	DefaultMaxSize = 1024
	// DefaultMaxGop 是缓存 GOP 个数上限的常用默认值（官方版 RingBuffer 的默认值）。
	DefaultMaxGop = 1
	// DefaultQueueSize 是订阅者实时数据队列的默认长度；重放的缓存数据另外占位，不占用这个长度。
	DefaultQueueSize = 512
)

var (
	// ErrSlowSubscriber 表示订阅者读得太慢、队列写满，被环踢掉。
	ErrSlowSubscriber = errors.New("ring: 订阅者读取太慢，已被断开")
	// ErrRingClosed 表示环已经关闭。
	ErrRingClosed = errors.New("ring: 环已关闭")
	// ErrSubscriberClosed 表示订阅者自己调用了 Close。
	ErrSubscriberClosed = errors.New("ring: 订阅者已关闭")
)

// SubOptions 是订阅选项，零值表示「要缓存、重放全部缓存的 GOP、队列用默认长度」。
type SubOptions struct {
	DemandGroup     string // 按需输出的协议名，只有同组读者连续观看时才回放最近一个 GOP。空值沿用普通回放。
	NoCache         bool   // 为真时不重放缓存，只收实时数据
	AllowColdReplay bool   // 仅调用方已原子验证该历史完整时，允许按需组首次重放。
	MaxGop          int    // 重放最后几个 GOP；0 或负数表示缓存里有几个都重放
	QueueSize       int    // 实时数据队列长度；0 或负数用 DefaultQueueSize
}

// Subscriber 是环的一个读取者。数据从 C() 读出；channel 被关闭后用 Err() 查看原因。
type Subscriber[T any] struct {
	readers      int    // 一个共享转封装订阅可以代表多个真实读者；普通订阅为 1。
	group        string // 退订和慢端被动断开都需要扣减本组读者。
	ring         *Ring[T]
	ch           chan Item[T]
	lazy         *lazyQueue[T]
	coldReplayed bool  // 仅本次按需冷历史经验证后实际入队。
	replayed     int   // 订阅时已放入队列的历史项数，实时写入不会改变它。
	err          error // 关闭原因，由环的锁保护；channel 关闭后才会被读取
}

// ReplayLen 返回订阅瞬间的历史项数，避免把并发到达的实时帧算进回溯窗口。
func (s *Subscriber[T]) ReplayLen() int { return s.replayed }

// ColdReplayed 告诉按需消费者已验证的首历史可以完整批量发出。
func (s *Subscriber[T]) ColdReplayed() bool { return s.coldReplayed }

// C 返回数据 channel。订阅者被关闭、踢掉或环关闭后，已入队的数据读完会看到 channel 关闭。
func (s *Subscriber[T]) C() <-chan Item[T] { return s.ch }

// Err 返回订阅者被关闭的原因，还没关闭时返回 nil。
func (s *Subscriber[T]) Err() error {
	s.ring.mu.Lock()
	defer s.ring.mu.Unlock()
	return s.err
}

// SetReaderCount 让一个共享转封装订阅代表真实的观看人数，物理订阅队列及按需组不变。
// 普通订阅默认一位；已关闭的订阅不再计数。最后一位离开时调用 Close。
func (s *Subscriber[T]) SetReaderCount(n int) {
	if n <= 0 {
		return
	}
	r := s.ring
	r.mu.Lock()
	if _, ok := r.subs[s]; ok && s.readers != n {
		r.readers += n - s.readers
		s.readers = n
		r.enqueue()
	}
	r.mu.Unlock()
	r.flushEvents()
}

// Close 关闭订阅者，可以重复调用，只有第一次生效。
func (s *Subscriber[T]) Close() {
	s.ring.mu.Lock()
	s.ring.detach(s, ErrSubscriberClosed)
	s.ring.mu.Unlock()
	s.ring.flushEvents()
}

// demandGroup 只记录本组是否收到过关键帧，帧数据仍由同一份缓存保存。
type demandGroup struct {
	readers int
	ready   bool
}

// Ring 是一路流的分发缓冲，可以被多个 goroutine 同时使用。
type Ring[T any] struct {
	mu        sync.Mutex
	st        *storage[T]
	groups    map[string]*demandGroup
	subs      map[*Subscriber[T]]struct{}
	readers   int // 所有订阅代表的真实读者数
	closed    bool
	onReaders func(int) // 订阅者数量变化回调，可能为空
	pending   []int     // 等待回调的订阅者数量，按发生顺序排队
	draining  bool      // 是否已有 goroutine 在依次执行 pending 里的回调
}

// New 创建一个环。maxSize 是缓存总批数上限（小于 MinSize 会抬到 MinSize），maxGop 是缓存 GOP 个数上限，
// onReaders 在订阅者数量变化时被回调（可以为 nil）：创建时先回调一次 0，之后每次增减都回调最新的数量，
// 所有回调按发生顺序依次执行，回调里可以再调用本环的方法。
func New[T any](maxSize, maxGop int, onReaders func(int)) *Ring[T] {
	r := &Ring[T]{
		st:        newStorage[T](maxSize, maxGop),
		subs:      map[*Subscriber[T]]struct{}{},
		onReaders: onReaders,
	}
	if onReaders != nil {
		onReaders(0)
	}
	return r
}

// Write 写入一条数据：先非阻塞地投递给所有订阅者（队列满的订阅者被踢掉），再写入 GOP 缓存。
func (r *Ring[T]) Write(data T, key bool) {
	r.WriteBatch([]T{data}, key)
}

// WriteBatch 把整批作为一个缓存单位，读者仍逐条收到数据。写入和订阅共用锁，避免订阅者只看到半批。
// 时间复杂度为 O(批内条数 × (订阅数 + 1))，队列满时只移除对应的慢读者。
func (r *Ring[T]) WriteBatch(batch []T, key bool) {
	if len(batch) == 0 {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	for s := range r.subs {
		if !s.offerBatch(batch, key) {
			r.detach(s, ErrSlowSubscriber)
		}
	}
	r.st.write(batch, key)
	if key {
		// 只遍历有读者的按需输出，最多 RTSP、TS 和 fMP4 三组。
		for _, group := range r.groups {
			group.ready = true
		}
	}
	r.mu.Unlock()
	r.flushEvents()
}

// offerBatch 非阻塞地逐条投递，首条数据沿用批次的 GOP 标记，让实时播放与回放顺序一致。
func (s *Subscriber[T]) offerBatch(batch []T, key bool) bool {
	if s.lazy != nil {
		return s.lazy.offerBatch(batch, key)
	}
	for i, data := range batch {
		select {
		case s.ch <- Item[T]{Data: data, Key: key && i == 0, More: i+1 < len(batch)}:
		default:
			return false
		}
	}
	return true
}

// Subscribe 加入一个订阅者：先把缓存里的 GOP 放进它的队列，再接收实时数据，两者在同一把锁里衔接，不会漏也不会重。
// 环已经关闭时返回一个已关闭的订阅者（Err 为 ErrRingClosed）。
func (r *Ring[T]) Subscribe(opts SubOptions) *Subscriber[T] { return r.subscribe(opts, false) }

// subscribe 在同一环锁内准备历史和读者登记，只有主动读取模式采用按需队列。
func (r *Ring[T]) subscribe(opts SubOptions, lazy bool) *Subscriber[T] {
	queue := opts.QueueSize
	if queue <= 0 {
		queue = DefaultQueueSize
	}
	r.mu.Lock()
	var replay []Item[T]
	cold := false
	if opts.DemandGroup != "" && !r.closed {
		ready := r.joinGroup(opts.DemandGroup)
		cold = !ready && opts.AllowColdReplay && !opts.NoCache
		opts.NoCache = opts.NoCache || (!ready && !opts.AllowColdReplay)
		opts.MaxGop = 1
	}
	if !opts.NoCache {
		replay = r.st.replay(opts.gopLimit())
	}
	s := r.newSubscriber(opts.DemandGroup, replay, queue, lazy)
	s.coldReplayed = cold && len(replay) > 0
	if r.closed {
		r.mu.Unlock()
		return s
	}
	r.subs[s] = struct{}{}
	r.readers++
	r.enqueue()
	r.mu.Unlock()
	r.flushEvents()
	return s
}

// newSubscriber 按读取方式准备队列，关闭的环不给任何新订阅者重放数据。
// 调用者持有环锁，历史已经是原环的独立快照。
func (r *Ring[T]) newSubscriber(group string, replay []Item[T], queue int, lazy bool) *Subscriber[T] {
	s := &Subscriber[T]{readers: 1, group: group, ring: r}
	if lazy {
		if r.closed {
			replay = nil
		}
		s.lazy = newLazyQueue(replay, len(replay)+queue)
	} else {
		s.ch = make(chan Item[T], len(replay)+queue)
	}
	if r.closed {
		s.err = ErrRingClosed
		s.closeQueue()
		return s
	}
	s.replayed = len(replay)
	if !lazy {
		for _, it := range replay {
			s.ch <- it
		}
	}
	return s
}

// joinGroup 在订阅锁内判断本组已有的回放范围，防止末位读者同时退出时错误重放。
func (r *Ring[T]) joinGroup(name string) bool {
	if r.groups == nil {
		r.groups = make(map[string]*demandGroup)
	}
	g := r.groups[name]
	if g == nil {
		g = &demandGroup{}
		r.groups[name] = g
	}
	g.readers++
	return g.ready
}

// gopLimit 把订阅选项里的 MaxGop 换成 storage.replay 的参数：0 或负数表示全部。
func (o SubOptions) gopLimit() int {
	if o.MaxGop <= 0 {
		return -1
	}
	return o.MaxGop
}

// ClearCache 清空 GOP 缓存，已有订阅者队列里的数据不受影响。
func (r *Ring[T]) ClearCache() {
	r.mu.Lock()
	r.st.clear()
	for _, group := range r.groups {
		group.ready = false
	}
	r.mu.Unlock()
}

// Cached 返回当前缓存的全部数据（按写入顺序）的副本。
func (r *Ring[T]) Cached() []Item[T] {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.st.replay(-1)
}

// Readers 返回当前订阅者数量。
func (r *Ring[T]) Readers() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.readers
}

// Close 关闭环：所有订阅者被摘掉（Err 为 ErrRingClosed），之后的写入被丢弃，可以重复调用。
func (r *Ring[T]) Close() {
	r.mu.Lock()
	r.closed = true
	for s := range r.subs {
		r.detach(s, ErrRingClosed)
	}
	r.mu.Unlock()
	r.flushEvents()
}

// detach 把订阅者摘掉并关闭它的 channel，记录原因，排一次数量变化回调。已经摘掉的订阅者不处理。
// 调用者必须持有 r.mu，并在解锁后调用 flushEvents。
func (r *Ring[T]) detach(s *Subscriber[T], reason error) {
	if _, ok := r.subs[s]; !ok {
		return
	}
	delete(r.subs, s)
	r.readers -= s.readers
	if g := r.groups[s.group]; g != nil {
		g.readers--
		if g.readers == 0 {
			delete(r.groups, s.group)
		}
	}
	s.err = reason
	s.closeQueue()
	r.enqueue()
}

// closeQueue 结束对应读取方式的队列，旧通道和主动读取都保留已排队数据。
func (s *Subscriber[T]) closeQueue() {
	if s.lazy != nil {
		s.lazy.close()
		return
	}
	close(s.ch)
}

// enqueue 把当前订阅者数量排进回调队列。调用者必须持有 r.mu。
func (r *Ring[T]) enqueue() {
	if r.onReaders != nil {
		r.pending = append(r.pending, r.readers)
	}
}

// flushEvents 在锁外按顺序执行排队的数量变化回调。同一时刻只有一个 goroutine 在执行，
// 回调里再触发新事件时只是排队，由外层循环继续执行，所以回调可以安全地再调用本环的方法。
func (r *Ring[T]) flushEvents() {
	r.mu.Lock()
	if r.draining || len(r.pending) == 0 {
		r.mu.Unlock()
		return
	}
	r.draining = true
	r.mu.Unlock()
	finished := false
	defer func() {
		if !finished { // 回调 panic：放弃执行权，让后面的事件能被下一次调用处理
			r.mu.Lock()
			r.draining = false
			r.mu.Unlock()
		}
	}()
	for {
		r.mu.Lock()
		if len(r.pending) == 0 {
			r.draining, finished = false, true
			r.mu.Unlock()
			return
		}
		n := r.pending[0]
		r.pending = r.pending[1:]
		r.mu.Unlock()
		r.onReaders(n)
	}
}
