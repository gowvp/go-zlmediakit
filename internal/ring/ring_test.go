package ring

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

// waitTimeout 是等待某个事件的上限：只用来让失败的用例不挂死，正常路径靠事件触发，不靠睡眠。
const waitTimeout = 5 * time.Second

// recv 从订阅者读一条数据，超时或 channel 已关闭都让用例失败。
func recv(t *testing.T, s *Subscriber[string]) Item[string] {
	t.Helper()
	select {
	case it, ok := <-s.C():
		if !ok {
			t.Fatalf("订阅者已被关闭：%v", s.Err())
		}
		return it
	case <-time.After(waitTimeout):
		t.Fatal("等待数据超时")
	}
	return Item[string]{}
}

// recvN 连续读 n 条，返回拼接后的数据字符串。
func recvN(t *testing.T, s *Subscriber[string], n int) string {
	t.Helper()
	var out []byte
	for range n {
		out = append(out, recv(t, s).Data...)
	}
	return string(out)
}

// expectClosed 断言订阅者的 channel 已经关闭（缓冲里剩下的数据先读完）。
func expectClosed[T any](t *testing.T, s *Subscriber[T]) {
	t.Helper()
	timeout := time.After(waitTimeout)
	for {
		select {
		case _, ok := <-s.C():
			if !ok {
				return
			}
		case <-timeout:
			t.Fatal("等待 channel 关闭超时")
		}
	}
}

// feed 按字符串写入环：大写字母是关键帧，小写字母是普通帧。
func feed(r *Ring[string], seq string) {
	for _, c := range seq {
		r.Write(string(c), c >= 'A' && c <= 'Z')
	}
}

// counts 记录订阅者数量回调收到的全部数值。
type counts struct {
	mu  sync.Mutex
	got []int
}

// add 记录一次回调。
func (c *counts) add(n int) {
	c.mu.Lock()
	c.got = append(c.got, n)
	c.mu.Unlock()
}

// list 返回已记录数值的副本。
func (c *counts) list() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.got)
}

// TestSubscribe_ReplaysCacheThenLive 新订阅者先收到缓存里的 GOP，再收到实时数据。
func TestSubscribe_ReplaysCacheThenLive(t *testing.T) {
	r := New[string](100, 2, nil)
	feed(r, "AaBb")
	s := r.Subscribe(SubOptions{})
	feed(r, "c")
	if s.ReplayLen() != 4 {
		t.Fatalf("实时写入改变了历史长度 %d", s.ReplayLen())
	}
	if got := recvN(t, s, 4); got != "AaBb" {
		t.Fatalf("重放 got %q", got)
	}
	it := recv(t, s)
	if it.Data != "c" || it.Key {
		t.Fatalf("实时 got %+v", it)
	}
}

// TestSubscribe_KeyFlagPreserved 重放和实时数据都带着关键帧标记。
func TestSubscribe_KeyFlagPreserved(t *testing.T) {
	r := New[string](100, 1, nil)
	feed(r, "Ab")
	s := r.Subscribe(SubOptions{})
	if a, b := recv(t, s), recv(t, s); !a.Key || b.Key {
		t.Fatalf("重放标记 got %v %v", a, b)
	}
	feed(r, "C")
	if c := recv(t, s); !c.Key {
		t.Fatalf("实时标记 got %v", c)
	}
}

// TestSubscribe_MaxGopLimitsReplay 订阅者可以限制重放的 GOP 个数。
func TestSubscribe_MaxGopLimitsReplay(t *testing.T) {
	r := New[string](100, 3, nil)
	feed(r, "AaBbCc")
	s := r.Subscribe(SubOptions{MaxGop: 1})
	if got := recvN(t, s, 2); got != "Cc" {
		t.Fatalf("got %q", got)
	}
	s2 := r.Subscribe(SubOptions{MaxGop: 2})
	if got := recvN(t, s2, 4); got != "BbCc" {
		t.Fatalf("got %q", got)
	}
}

// TestSubscribe_NoCache 不要缓存的订阅者只收实时数据。
func TestSubscribe_NoCache(t *testing.T) {
	r := New[string](100, 1, nil)
	feed(r, "Aa")
	s := r.Subscribe(SubOptions{NoCache: true})
	feed(r, "b")
	if got := recvN(t, s, 1); got != "b" {
		t.Fatalf("got %q", got)
	}
}

// TestSubscribe_JoinAfterClear 清空缓存后加入的订阅者没有重放；没有关键帧前的普通帧只实时投递、不缓存。
func TestSubscribe_JoinAfterClear(t *testing.T) {
	r := New[string](100, 1, nil)
	feed(r, "Aa")
	r.ClearCache()
	s := r.Subscribe(SubOptions{})
	feed(r, "b")
	if got := recvN(t, s, 1); got != "b" {
		t.Fatalf("got %q", got)
	}
	if c := r.Cached(); len(c) != 0 {
		t.Fatalf("普通帧不应进缓存 got %v", c)
	}
	feed(r, "Cd")
	if got := dataOf(r.Cached()); got != "Cd" {
		t.Fatalf("cached got %q", got)
	}
}

// TestSubscribe_ReplayLargerThanQueue 重放的条数比队列上限多时，订阅者不会因此被踢。
func TestSubscribe_ReplayLargerThanQueue(t *testing.T) {
	r := New[string](100, 1, nil)
	feed(r, "Aabcdefghi")
	s := r.Subscribe(SubOptions{QueueSize: 2})
	if got := recvN(t, s, 10); got != "Aabcdefghi" {
		t.Fatalf("got %q", got)
	}
	if err := s.Err(); err != nil {
		t.Fatalf("不应被踢：%v", err)
	}
}

// TestSubscribe_MultipleSubscribersAllReceive 多个订阅者各自收到完整数据。
func TestSubscribe_MultipleSubscribersAllReceive(t *testing.T) {
	r := New[string](100, 1, nil)
	subs := []*Subscriber[string]{r.Subscribe(SubOptions{}), r.Subscribe(SubOptions{}), r.Subscribe(SubOptions{})}
	feed(r, "Aab")
	for i, s := range subs {
		if got := recvN(t, s, 3); got != "Aab" {
			t.Errorf("订阅者 %d got %q", i, got)
		}
	}
	if r.Readers() != 3 {
		t.Fatalf("Readers got %d", r.Readers())
	}
}

// TestWrite_NeverBlocks 订阅者一条都不读，写入者也不会被拖住。
func TestWrite_NeverBlocks(t *testing.T) {
	r := New[string](100, 1, nil)
	r.Subscribe(SubOptions{QueueSize: 1})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 10000 {
			r.Write("x", false)
		}
	}()
	select {
	case <-done:
	case <-time.After(waitTimeout):
		t.Fatal("写入被慢订阅者阻塞")
	}
}

// TestSubscriber_SlowIsKicked 队列写满的订阅者被踢掉：已入队的数据还能读完，随后 channel 关闭，其他订阅者不受影响。
func TestSubscriber_SlowIsKicked(t *testing.T) {
	var c counts
	r := New[string](100, 1, c.add)
	slow := r.Subscribe(SubOptions{NoCache: true, QueueSize: 2})
	fast := r.Subscribe(SubOptions{NoCache: true, QueueSize: 16})
	feed(r, "abcde")
	if got := recvN(t, fast, 5); got != "abcde" {
		t.Fatalf("快订阅者 got %q", got)
	}
	var got []byte
	for it := range slow.C() {
		got = append(got, it.Data...)
	}
	if string(got) != "ab" {
		t.Fatalf("慢订阅者只应收到入队的两条，got %q", got)
	}
	if !errors.Is(slow.Err(), ErrSlowSubscriber) {
		t.Fatalf("Err got %v", slow.Err())
	}
	if r.Readers() != 1 {
		t.Fatalf("Readers got %d", r.Readers())
	}
	if want := []int{0, 1, 2, 1}; !slices.Equal(c.list(), want) {
		t.Fatalf("回调 got %v want %v", c.list(), want)
	}
	feed(r, "f")
	if got := recvN(t, fast, 1); got != "f" {
		t.Fatalf("got %q", got)
	}
}

// TestSubscriber_CloseIdempotent 订阅者可以重复关闭，关闭后 channel 关闭、不再收到数据。
func TestSubscriber_CloseIdempotent(t *testing.T) {
	r := New[string](100, 1, nil)
	s := r.Subscribe(SubOptions{})
	s.Close()
	s.Close()
	expectClosed(t, s)
	if !errors.Is(s.Err(), ErrSubscriberClosed) {
		t.Fatalf("Err got %v", s.Err())
	}
	if r.Readers() != 0 {
		t.Fatalf("Readers got %d", r.Readers())
	}
	feed(r, "a")
}

// TestSubscriber_ErrBeforeClose 订阅者没被关闭前 Err 为空。
func TestSubscriber_ErrBeforeClose(t *testing.T) {
	r := New[string](100, 1, nil)
	if err := r.Subscribe(SubOptions{}).Err(); err != nil {
		t.Fatal(err)
	}
}

// TestRing_CloseDetachesAll 关闭环后所有订阅者被摘掉，之后加入的订阅者立刻是已关闭状态，写入无副作用。
func TestRing_CloseDetachesAll(t *testing.T) {
	var c counts
	r := New[string](100, 1, c.add)
	a, b := r.Subscribe(SubOptions{}), r.Subscribe(SubOptions{})
	r.Close()
	r.Close()
	for _, s := range []*Subscriber[string]{a, b} {
		expectClosed(t, s)
		if !errors.Is(s.Err(), ErrRingClosed) {
			t.Fatalf("Err got %v", s.Err())
		}
	}
	late := r.Subscribe(SubOptions{})
	expectClosed(t, late)
	if !errors.Is(late.Err(), ErrRingClosed) {
		t.Fatalf("Err got %v", late.Err())
	}
	feed(r, "Aa")
	if got := c.list(); got[len(got)-1] != 0 || r.Readers() != 0 {
		t.Fatalf("回调 got %v", got)
	}
}

// TestOnReaders_InitialZeroAndCounts 构造时先回调 0，之后订阅者增减都回调最新总数。
func TestOnReaders_InitialZeroAndCounts(t *testing.T) {
	var c counts
	r := New[string](100, 1, c.add)
	if !slices.Equal(c.list(), []int{0}) {
		t.Fatalf("构造时应回调 0，got %v", c.list())
	}
	a := r.Subscribe(SubOptions{})
	b := r.Subscribe(SubOptions{})
	a.Close()
	b.Close()
	if want := []int{0, 1, 2, 1, 0}; !slices.Equal(c.list(), want) {
		t.Fatalf("got %v want %v", c.list(), want)
	}
}

// TestOnReaders_CloseTwiceCountsOnce 重复关闭只计一次。
func TestOnReaders_CloseTwiceCountsOnce(t *testing.T) {
	var c counts
	r := New[string](100, 1, c.add)
	s := r.Subscribe(SubOptions{})
	s.Close()
	s.Close()
	if want := []int{0, 1, 0}; !slices.Equal(c.list(), want) {
		t.Fatalf("got %v want %v", c.list(), want)
	}
}

// TestOnReaders_OrderUnderConcurrency 多个 goroutine 同时加入和离开，回调序列仍然逐次加一或减一、不出现负数、最终回到 0。
func TestOnReaders_OrderUnderConcurrency(t *testing.T) {
	var c counts
	r := New[string](100, 1, c.add)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				r.Subscribe(SubOptions{}).Close()
			}
		}()
	}
	wg.Wait()
	got := c.list()
	if len(got) != 1+8*50*2 || got[len(got)-1] != 0 {
		t.Fatalf("回调次数 %d，最后 %d", len(got), got[len(got)-1])
	}
	for i := 1; i < len(got); i++ {
		if d := got[i] - got[i-1]; (d != 1 && d != -1) || got[i] < 0 {
			t.Fatalf("第 %d 次回调不连续：%d -> %d", i, got[i-1], got[i])
		}
	}
}

// TestOnReaders_ReentrantSubscribe 回调里再订阅、再关闭不会死锁，回调仍然按顺序执行。
func TestOnReaders_ReentrantSubscribe(t *testing.T) {
	var c counts
	var r *Ring[string]
	var once sync.Once
	r = New[string](100, 1, func(n int) {
		c.add(n)
		if n == 1 {
			once.Do(func() { r.Subscribe(SubOptions{}).Close() })
		}
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Subscribe(SubOptions{})
	}()
	select {
	case <-done:
	case <-time.After(waitTimeout):
		t.Fatal("回调里重入导致死锁")
	}
	if want := []int{0, 1, 2, 1}; !slices.Equal(c.list(), want) {
		t.Fatalf("got %v want %v", c.list(), want)
	}
}

// TestRing_ConcurrentWriteSubscribeClose 写入、订阅、关闭、清缓存同时进行（配合 -race 检查数据竞争）。
func TestRing_ConcurrentWriteSubscribeClose(t *testing.T) {
	r := New[string](64, 2, nil)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 2000 {
			r.Write("x", i%10 == 0)
			if i%500 == 0 {
				r.ClearCache()
			}
		}
	}()
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				s := r.Subscribe(SubOptions{QueueSize: 8})
				select {
				case <-s.C():
				default:
				}
				s.Close()
			}
		}()
	}
	wg.Wait()
	if r.Readers() != 0 {
		t.Fatalf("Readers got %d", r.Readers())
	}
}

// TestOnReaders_PanicDoesNotWedge 回调 panic 之后，后面的回调仍然能继续执行，不会被卡住。
func TestOnReaders_PanicDoesNotWedge(t *testing.T) {
	var c counts
	r := New[string](100, 1, func(n int) {
		c.add(n)
		if n == 1 {
			panic("回调出错")
		}
	})
	func() {
		defer func() { _ = recover() }() // 尽力清理：这里只关心 panic 之后环还能用
		r.Subscribe(SubOptions{})
	}()
	r.Subscribe(SubOptions{})
	if got := c.list(); got[len(got)-1] != 2 {
		t.Fatalf("got %v", got)
	}
}

// TestWriteBatch 验证一批写入：除最后一条外 More 为真，只有批首带 Key，新订阅者回放时批边界不变。
func TestWriteBatch(t *testing.T) {
	r := New[string](DefaultMaxSize, DefaultMaxGop, nil)
	sub := r.Subscribe(SubOptions{})
	defer sub.Close()
	r.WriteBatch([]string{"k", "a", "b"}, true)
	r.Write("c", false)
	want := []Item[string]{{Data: "k", Key: true, More: true}, {Data: "a", More: true}, {Data: "b"}, {Data: "c"}}
	for i, w := range want {
		if got := recv(t, sub); got != w {
			t.Fatalf("第 %d 条 %+v，期望 %+v", i, got, w)
		}
	}
	late := r.Subscribe(SubOptions{})
	defer late.Close()
	for i, w := range want {
		if got := recv(t, late); got != w {
			t.Fatalf("回放第 %d 条 %+v，期望 %+v", i, got, w)
		}
	}
}

// TestWriteBatchEdge 验证空批什么也不做，关闭后的环丢弃整批，队列太小的订阅者被踢掉且不影响其他订阅者。
func TestWriteBatchEdge(t *testing.T) {
	r := New[string](DefaultMaxSize, DefaultMaxGop, nil)
	slow := r.Subscribe(SubOptions{QueueSize: 1})
	fast := r.Subscribe(SubOptions{QueueSize: 4})
	r.WriteBatch(nil, false)
	if len(fast.C()) != 0 {
		t.Fatal("空批写入了数据")
	}
	r.WriteBatch([]string{"a", "b", "c"}, true)
	if !errors.Is(slow.Err(), ErrSlowSubscriber) || fast.Err() != nil || len(fast.C()) != 3 {
		t.Fatalf("慢订阅者处理不对 %v %d", slow.Err(), len(fast.C()))
	}
	r.Close()
	r.WriteBatch([]string{"x"}, false)
	if len(r.Cached()) != 3 {
		t.Fatal("关闭后仍写入了缓存")
	}
}

// TestDefaultQueue512 验证默认实时队列缩减后仍能完整逐项投递，明示大容量不受影响。
func TestDefaultQueue512(t *testing.T) {
	r := New[int](100, 1, nil)
	defer r.Close()
	r.Write(99, true)
	def := r.Subscribe(SubOptions{})
	defer def.Close()
	large := r.Subscribe(SubOptions{NoCache: true, QueueSize: 1024})
	defer large.Close()
	if def.ReplayLen() != 1 || cap(def.C()) != 513 || cap(large.C()) != 1024 {
		t.Fatalf("默认容量、重放或显式容量改变: %d %d %d", def.ReplayLen(), cap(def.C()), cap(large.C()))
	}
	if v := <-def.C(); !v.Key || v.Data != 99 {
		t.Fatal("关键帧重放丢失")
	}
	// 已读完重放项，它在 channel 中与实时队列共用槽位；此次不调度读者，填至其实际容量。
	for i := range cap(def.C()) {
		r.Write(i, false)
	}
	if def.Err() != nil {
		t.Fatalf("正常队列提前被踢: %v", def.Err())
	}
	r.Write(513, false)
	if def.Err() != ErrSlowSubscriber || large.Err() != nil {
		t.Fatal("慢端隔离或显式覆盖失效")
	}
	for i := range cap(def.C()) {
		if v := <-def.C(); v.Data != i {
			t.Fatalf("顺序错误 %d", i)
		}
	}
	if _, ok := <-def.C(); ok {
		t.Fatal("慢端未关闭")
	}
}

// TestSharedSubscriptionReaderCount ensures a single physical subscription can represent
// multiple real subscribers without changing replay/demand and that detach subtracts all.
// TestSharedSubscriptionReaderCount 验证一个共享订阅代表多个真实观看者时读者计数与关闭一致。
func TestSharedSubscriptionReaderCount(t *testing.T) {
	var events []int
	r := New[int](32, 1, func(n int) { events = append(events, n) })
	defer r.Close()
	s := r.Subscribe(SubOptions{DemandGroup: "shared"})
	s.SetReaderCount(3)
	if r.Readers() != 3 || cap(s.C()) != DefaultQueueSize {
		t.Fatal("shared count altered physical queue")
	}
	s.SetReaderCount(2)
	s.Close()
	s.SetReaderCount(99)
	if r.Readers() != 0 {
		t.Fatal("closed shared subscriber still counted")
	}
	want := []int{0, 1, 3, 2, 0}
	if len(events) != len(want) {
		t.Fatalf("events=%v", events)
	}
	for i, n := range events {
		if n != want[i] {
			t.Fatalf("events=%v", events)
		}
	}
}
