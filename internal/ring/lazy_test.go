package ring

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// lazyRecv 等待一次主动读取通知，必须得到一项实际数据。
func lazyRecv[T any](t *testing.T, s *LazySubscriber[T]) Item[T] {
	t.Helper()
	select {
	case <-s.Ready():
		it, ok, closed := s.Pull()
		if !ok || closed {
			t.Fatalf("主动读取缺失数据：%v", s.Err())
		}
		return it
	case <-time.After(waitTimeout):
		t.Fatal("主动读取等待超时")
	}
	return Item[T]{}
}

// TestLazyReplayAndOverflowMatchesChannel 验证重放、总容量和批次溢出前缀与原通道完全一致。
func TestLazyReplayAndOverflowMatchesChannel(t *testing.T) {
	r := New[int](1024, 1, nil)
	r.WriteBatch([]int{1, 2, 3}, true)
	opt := SubOptions{QueueSize: 2}
	normal, lazy := r.Subscribe(opt), r.LazySubscribe(opt)
	defer normal.Close()
	defer lazy.Close()
	if lazy.ReplayLen() != 3 {
		t.Fatal("历史长度不一致")
	}
	if a, b := <-normal.C(), lazyRecv(t, lazy); a != b {
		t.Fatalf("历史不一致 %v %v", a, b)
	}
	r.WriteBatch([]int{4, 5, 6, 7}, false)
	if !errors.Is(normal.Err(), ErrSlowSubscriber) || !errors.Is(lazy.Err(), ErrSlowSubscriber) {
		t.Fatal("容量满应断开")
	}
	for want := range normal.C() {
		if got := lazyRecv(t, lazy); got != want {
			t.Fatalf("溢出前缀不一致 %v %v", got, want)
		}
	}
	if _, ok, closed := lazy.Pull(); ok || !closed {
		t.Fatal("排空后应关闭")
	}
}

// TestLazyHealthyReaderIndependent 验证慢端只被单独摘除，健康端持续收消息。
func TestLazyHealthyReaderIndependent(t *testing.T) {
	r := New[int](1024, 1, nil)
	slow := r.LazySubscribe(SubOptions{QueueSize: 2, NoCache: true})
	healthy := r.LazySubscribe(SubOptions{QueueSize: 2, NoCache: true})
	defer healthy.Close()
	defer slow.Close()
	r.WriteBatch([]int{1, 2}, true)
	for i := 1; i <= 2; i++ {
		if it := lazyRecv(t, healthy); it.Data != i {
			t.Fatalf("健康读者顺序: %v", it)
		}
	}
	r.Write(3, false)
	if !errors.Is(slow.Err(), ErrSlowSubscriber) || r.Readers() != 1 {
		t.Fatal("慢端未独立摘除")
	}
	if got := lazyRecv(t, healthy); got.Data != 3 {
		t.Fatal("健康读者丢失")
	}
	r.Close()
	select {
	case <-healthy.Ready():
		if _, ok, closed := healthy.Pull(); ok || !closed {
			t.Fatal("关闭未唤醒")
		}
	case <-time.After(waitTimeout):
		t.Fatal("关闭通知丢失")
	}
}

// TestLazyConcurrentWakeAndDrain 验证并发生产/消费期间不会丢通知、乱序，关闭时排空。
func TestLazyConcurrentWakeAndDrain(t *testing.T) {
	r := New[int](1024, 1, nil)
	s := r.LazySubscribe(SubOptions{QueueSize: 2048, NoCache: true})
	defer s.Close()
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 1000 {
			r.Write(i, false)
		}
		r.Close()
	})
	for want := range 1000 {
		if got := lazyRecv(t, s); got.Data != want {
			t.Fatalf("顺序 %v ≠ %v", got.Data, want)
		}
	}
	wg.Wait()
	select {
	case <-s.Ready():
		if _, ok, closed := s.Pull(); ok || !closed {
			t.Fatal("排空后未结束")
		}
	case <-time.After(waitTimeout):
		t.Fatal("关闭通知丢失")
	}
}

// TestLazyMaxBatchAndWrap 验证1024条最大批次容量、部分消费后的循环下标及扩容。
func TestLazyMaxBatchAndWrap(t *testing.T) {
	r := New[int](1024, 1, nil)
	normal, lazy := r.Subscribe(SubOptions{QueueSize: 1024}), r.LazySubscribe(SubOptions{QueueSize: 1024})
	defer normal.Close()
	defer lazy.Close()
	for _, n := range []int{5, 13, 37, 200, 1024} {
		batch := make([]int, n)
		for i := range batch {
			batch[i] = i
		}
		r.WriteBatch(batch, true)
		for range n {
			if a, b := <-normal.C(), lazyRecv(t, lazy); a != b {
				t.Fatalf("批次不同 %v %v", a, b)
			}
		}
	}
	if lazy.Err() != nil {
		t.Fatal(lazy.Err())
	}
}

// TestLazyClosedAndDemandGroup 验证已关闭环和按需组读者生命周期保持原语义。
func TestLazyClosedAndDemandGroup(t *testing.T) {
	r := New[int](1024, 1, nil)
	r.Write(1, true)
	a := r.LazySubscribe(SubOptions{DemandGroup: "x"})
	if a.ReplayLen() != 0 {
		t.Fatal("按需首读者不应重放")
	}
	r.Write(2, true)
	b := r.LazySubscribe(SubOptions{DemandGroup: "x"})
	if b.ReplayLen() != 1 {
		t.Fatal("连续读者应重放")
	}
	a.Close()
	b.Close()
	r.Close()
	c := r.LazySubscribe(SubOptions{})
	if c.ReplayLen() != 0 || !errors.Is(c.Err(), ErrRingClosed) {
		t.Fatal("关闭环不得重放")
	}
	if _, ok, closed := c.Pull(); ok || !closed {
		t.Fatal("关闭环仍可读")
	}
}

// BenchmarkLazyRTMPSubscriptions 比较1000观众真实历史前缀及典型实时批次的分配。
func BenchmarkLazyRTMPSubscriptions(b *testing.B) {
	for _, sources := range []int{1, 500} {
		for _, lazy := range []bool{false, true} {
			b.Run(fmt.Sprintf("sources=%d/lazy=%t", sources, lazy), func(b *testing.B) {
				benchmarkSubscriptions(b, sources, lazy)
			})
		}
	}
}

// benchmarkSubscriptions 保持源数量、读者数量和队列容量相同，只替换读取方式。
func benchmarkSubscriptions(b *testing.B, sources int, lazy bool) {
	rings := make([]*Ring[*int], sources)
	data := new(1)
	replay := make([]*int, 100)
	for i := range replay {
		replay[i] = data
	}
	for i := range rings {
		rings[i] = New[*int](1024, 1, nil)
		rings[i].WriteBatch(replay, true)
	}
	b.ReportAllocs()
	for b.Loop() {
		for _, r := range rings {
			r.WriteBatch(replay, true)
			if lazy {
				benchmarkLazyGroup(r, 1000/sources, data)
			} else {
				benchmarkChannelGroup(r, 1000/sources, data)
			}
		}
	}
}

// benchmarkLazyGroup 同时建立所有主动读者、消费历史和实时批次，再退出。
func benchmarkLazyGroup(r *Ring[*int], n int, data *int) {
	subs := make([]*LazySubscriber[*int], n)
	for i := range subs {
		subs[i] = r.LazySubscribe(SubOptions{QueueSize: 1024})
	}
	for _, s := range subs {
		for range s.ReplayLen() {
			s.Pull()
		}
	}
	r.WriteBatch([]*int{data, data, data, data}, false)
	for _, s := range subs {
		for range 4 {
			s.Pull()
		}
		s.Close()
	}
}

// benchmarkChannelGroup 同时建立所有原通道读者、消费历史和相同实时批次，再退出。
func benchmarkChannelGroup(r *Ring[*int], n int, data *int) {
	subs := make([]*Subscriber[*int], n)
	for i := range subs {
		subs[i] = r.Subscribe(SubOptions{QueueSize: 1024})
	}
	for _, s := range subs {
		for range s.ReplayLen() {
			<-s.C()
		}
	}
	r.WriteBatch([]*int{data, data, data, data}, false)
	for _, s := range subs {
		for range 4 {
			<-s.C()
		}
		s.Close()
	}
}

// TestLazyCircularGrowthWhileOccupied 验证尚有待消费条目时环绕和扩大实时队列仍有序。
func TestLazyCircularGrowthWhileOccupied(t *testing.T) {
	r := New[int](1024, 1, nil)
	s := r.LazySubscribe(SubOptions{NoCache: true, QueueSize: 64})
	defer s.Close()
	for i := range 8 {
		r.Write(i, false)
	}
	for i := range 5 {
		if it := lazyRecv(t, s); it.Data != i {
			t.Fatal("初始顺序错误")
		}
	}
	for i := 8; i < 23; i++ {
		r.Write(i, false)
	}
	for i := 5; i < 23; i++ {
		if it := lazyRecv(t, s); it.Data != i {
			t.Fatal("环绕/扩大顺序错误")
		}
	}
}
