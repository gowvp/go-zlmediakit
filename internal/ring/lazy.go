package ring

import "sync"

// LazySubscriber 是只供单消费者主动读取的订阅，历史直接逐项读取，实时队列按需增长。
type LazySubscriber[T any] struct{ sub *Subscriber[T] }

// Ready 通知有待处理数据或订阅结束。单消费者每次收到通知后调用 Pull。
func (s *LazySubscriber[T]) Ready() <-chan struct{} { return s.sub.lazy.ready }

// Pull 返回一条有序数据，关闭后仍可排空已有数据。closed 只表示已经没有数据可读。
func (s *LazySubscriber[T]) Pull() (Item[T], bool, bool) { return s.sub.lazy.pull() }

// ReplayLen 返回订阅切点已有的历史长度。
func (s *LazySubscriber[T]) ReplayLen() int { return s.sub.ReplayLen() }

// Close 关闭订阅并扣减环上的读者计数。
func (s *LazySubscriber[T]) Close() { s.sub.Close() }

// Err 返回订阅关闭原因。
func (s *LazySubscriber[T]) Err() error { return s.sub.Err() }

// LazySubscribe 保留 Subscribe 的缓存、容量和读者计数语义，不提前分配整个通道容量。
func (r *Ring[T]) LazySubscribe(opts SubOptions) *LazySubscriber[T] {
	return &LazySubscriber[T]{sub: r.subscribe(opts, true)}
}

// lazyQueue 的锁只保护短队列操作，不在持锁时进行网络发送或读者回调。
type lazyQueue[T any] struct {
	mu                 sync.Mutex
	ready              chan struct{}
	replay             []Item[T]
	data               []Item[T]
	head, count, limit int
	closed             bool
}

// newLazyQueue 接管订阅时已复制的历史，容量仍然是旧通道的历史项数加实时额度。
func newLazyQueue[T any](replay []Item[T], limit int) *lazyQueue[T] {
	q := &lazyQueue[T]{ready: make(chan struct{}, 1), replay: replay, limit: limit}
	q.signal()
	return q
}

// signal 在队列锁内通知消费者；缓冲一个就足够，Pull 会继续重臂。
func (q *lazyQueue[T]) signal() {
	if q.closed || len(q.replay)+q.count == 0 {
		return
	}
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

// offerBatch 按原总容量逐项接收批次前缀；溢出时保留已经接收的前缀，More 仍指原批次。
func (q *lazyQueue[T]) offerBatch(batch []T, key bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	n := min(len(batch), q.limit-len(q.replay)-q.count)
	if n > 0 {
		q.grow(q.count + n)
		for i, data := range batch[:n] {
			at := (q.head + q.count) % len(q.data)
			q.data[at] = Item[T]{Data: data, Key: key && i == 0, More: i+1 < len(batch)}
			q.count++
		}
		q.signal()
	}
	return n == len(batch)
}

// grow 按需扩大实时循环队列，复制仍未消费的项；历史不再复制进队列。
func (q *lazyQueue[T]) grow(need int) {
	if need <= len(q.data) {
		return
	}
	size := min(q.limit, max(8, len(q.data)*2, need))
	data := make([]Item[T], size)
	if q.count > 0 {
		n := min(q.count, len(q.data)-q.head)
		copy(data, q.data[q.head:q.head+n])
		copy(data[n:], q.data[:q.count-n])
	}
	q.data = data
	q.head = 0
}

// pull 清除已消费的引用，并优先读取订阅时的历史，保证实时数据不会越过缓存。
func (q *lazyQueue[T]) pull() (item Item[T], available, closed bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		select {
		case <-q.ready:
		default:
		}
	}
	switch {
	case len(q.replay) > 0:
		item = q.replay[0]
		q.replay[0] = Item[T]{}
		q.replay = q.replay[1:]
		if len(q.replay) == 0 {
			q.replay = nil
		}
	case q.count > 0:
		item = q.data[q.head]
		q.data[q.head] = Item[T]{}
		q.head = (q.head + 1) % len(q.data)
		q.count--
	default:
		return item, false, q.closed
	}
	q.signal()
	return item, true, false
}

// close 在读者被摘除时唤醒等待者，已经接收的数据仍可被排空。
func (q *lazyQueue[T]) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		q.closed = true
		close(q.ready)
	}
}
