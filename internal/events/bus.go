// Package events 提供类型化的进程内事件总线，用来分发配置重载、流注册与注销等内部事件。
//
// 一种事件对应一个 Bus[T]，T 由使用方定义（比如 struct），订阅和发布都有编译期类型检查，
// 不用字符串事件名，也不做任意参数转换。
package events

import (
	"slices"
	"sync"
	"sync/atomic"
)

// subscription 是一次订阅。active 在取消时置为 false，
// 让「已经在本次发布的快照里、但在被调用前就取消了」的订阅者不再被调用。
type subscription[T any] struct {
	fn     func(T)
	active atomic.Bool
}

// Bus 是某一种事件的发布订阅中心。零值可直接使用，并发安全；使用后不能复制。
type Bus[T any] struct {
	mu   sync.Mutex
	subs []*subscription[T]
}

// Subscribe 订阅事件，返回取消订阅的函数（可重复调用，重复调用无副作用）。
// fn 为 nil 时不登记，返回的取消函数什么也不做。
// 回调里可以再次订阅或取消订阅：新订阅者从下一次 Emit 开始收到，已取消的订阅者不会再被调用。
func (b *Bus[T]) Subscribe(fn func(T)) (cancel func()) {
	if fn == nil {
		return func() {}
	}
	s := &subscription[T]{fn: fn}
	s.active.Store(true)
	b.mu.Lock()
	b.subs = append(b.subs, s)
	b.mu.Unlock()
	return func() { b.remove(s) }
}

// remove 取消一个订阅：先置失效，再从订阅表里摘掉。
// 摘除时新建切片而不是原地删除，这样正在遍历旧快照的 Emit 不受影响。
func (b *Bus[T]) remove(s *subscription[T]) {
	s.active.Store(false)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs = slices.DeleteFunc(slices.Clone(b.subs), func(x *subscription[T]) bool { return x == s })
}

// Emit 按订阅顺序同步调用所有订阅者。调用时不持有锁，所以回调里可以安全地订阅、取消、
// 甚至再次 Emit。回调 panic 会原样传给 Emit 的调用方，总线本身不受影响。
// 订阅者想异步处理，自己在回调里开 goroutine。
func (b *Bus[T]) Emit(v T) {
	b.mu.Lock()
	snapshot := b.subs
	b.mu.Unlock()
	for _, s := range snapshot {
		if s.active.Load() {
			s.fn(v)
		}
	}
}
