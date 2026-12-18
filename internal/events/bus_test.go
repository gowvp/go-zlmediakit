package events

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

// TestBus_Order 订阅者按订阅顺序被调用，每个都收到同一份事件。
func TestBus_Order(t *testing.T) {
	var b Bus[string]
	var got []string
	for _, name := range []string{"a", "b", "c"} {
		b.Subscribe(func(v string) { got = append(got, name+":"+v) })
	}
	b.Emit("x")
	if want := []string{"a:x", "b:x", "c:x"}; !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// TestBus_NoSubscribers 没有订阅者时发布不出错；订阅 nil 被忽略。
func TestBus_NoSubscribers(t *testing.T) {
	var b Bus[int]
	b.Emit(1)
	cancel := b.Subscribe(nil)
	cancel()
	b.Emit(2)
}

// TestBus_NilHandler 订阅 nil 回调不登记，不会导致发布时 panic。
func TestBus_NilHandler(t *testing.T) {
	var b Bus[int]
	var n int
	b.Subscribe(nil)
	b.Subscribe(func(int) { n++ })
	b.Emit(1)
	if n != 1 {
		t.Fatalf("n = %d", n)
	}
}

// TestBus_CancelTwice 重复取消无副作用，取消后不再收到事件，别的订阅者不受影响。
func TestBus_CancelTwice(t *testing.T) {
	var b Bus[int]
	var a, c int
	cancelA := b.Subscribe(func(int) { a++ })
	b.Subscribe(func(int) { c++ })
	b.Emit(1)
	cancelA()
	cancelA()
	b.Emit(2)
	if a != 1 || c != 2 {
		t.Fatalf("a=%d c=%d", a, c)
	}
}

// TestBus_SubscribeInCallback 回调里新增订阅：新订阅者从下一次发布开始收到，本次不收到。
func TestBus_SubscribeInCallback(t *testing.T) {
	var b Bus[int]
	var late int
	var once sync.Once
	b.Subscribe(func(int) {
		once.Do(func() { b.Subscribe(func(int) { late++ }) })
	})
	b.Emit(1)
	if late != 0 {
		t.Fatalf("新订阅者不应收到本次事件: %d", late)
	}
	b.Emit(2)
	if late != 1 {
		t.Fatalf("新订阅者应收到下一次事件: %d", late)
	}
}

// TestBus_CancelInCallback 回调里取消排在后面的订阅者：它在本次发布里就不会再被调用；
// 回调取消自己也安全。
func TestBus_CancelInCallback(t *testing.T) {
	var b Bus[int]
	var first, second int
	var cancelSecond, cancelFirst func()
	cancelFirst = b.Subscribe(func(int) {
		first++
		cancelSecond()
		cancelFirst()
	})
	cancelSecond = b.Subscribe(func(int) { second++ })
	b.Emit(1)
	b.Emit(2)
	if first != 1 || second != 0 {
		t.Fatalf("first=%d second=%d", first, second)
	}
}

// TestBus_Reentrant 回调里再次发布另一轮事件不会死锁（发布时不持锁）。
func TestBus_Reentrant(t *testing.T) {
	var b Bus[int]
	var seen []int
	b.Subscribe(func(v int) {
		seen = append(seen, v)
		if v < 3 {
			b.Emit(v + 1)
		}
	})
	b.Emit(1)
	if !slices.Equal(seen, []int{1, 2, 3}) {
		t.Fatalf("seen = %v", seen)
	}
}

// TestBus_PanicInHandler 回调 panic 会传给发布者，总线之后仍可正常使用。
func TestBus_PanicInHandler(t *testing.T) {
	var b Bus[int]
	cancel := b.Subscribe(func(int) { panic("boom") })
	func() {
		defer func() {
			if recover() == nil {
				t.Error("panic 应传给 Emit 的调用方")
			}
		}()
		b.Emit(1)
	}()
	cancel()
	var n int
	b.Subscribe(func(int) { n++ })
	b.Emit(2)
	if n != 1 {
		t.Fatalf("n = %d", n)
	}
}

// TestBus_Race 并发：多个 goroutine 同时订阅、取消、发布，-race 下不能有数据竞争，
// 常驻订阅者收到的事件数等于发布次数。
func TestBus_Race(t *testing.T) {
	var b Bus[int]
	var total atomic.Int64
	b.Subscribe(func(int) { total.Add(1) })
	const workers, rounds = 8, 200
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for i := range rounds {
				cancel := b.Subscribe(func(int) {})
				b.Emit(i)
				cancel()
			}
		})
	}
	wg.Wait()
	if total.Load() != workers*rounds {
		t.Fatalf("total = %d", total.Load())
	}
}
