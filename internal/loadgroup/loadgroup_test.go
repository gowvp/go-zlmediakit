package loadgroup

import (
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"
)

// fakeClock 是可手动拨动的时钟，让负载计算的测试不依赖真实时间。
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

// Now 返回当前假时间。
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// Advance 把假时间往后拨 d。
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// newClockPool 创建用假时钟的分组池并返回时钟，起点对齐到格子边界，方便算期望值。
func newClockPool(n int) (*Pool, *fakeClock) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	return newPool(n, EventPollerPrefix, clk.Now), clk
}

// newTestPool 创建用假时钟的分组池，不需要拨动时间的用例用它。
func newTestPool(n int) *Pool {
	return newPool(n, EventPollerPrefix, (&fakeClock{t: time.Unix(1_800_000_000, 0)}).Now)
}

// TestNewPool_sizeAndNames 覆盖：条数等于 n、名字带序号、初始 fd_count 为 1（唤醒管道）、load 与 delay 为 0。
func TestNewPool_sizeAndNames(t *testing.T) {
	for _, n := range []int{1, 2, 3, 4, 6, 64} {
		p := newTestPool(n)
		stats := p.Snapshot()
		if len(stats) != n || p.Size() != n || len(p.Groups()) != n {
			t.Fatalf("n=%d 实际 %d 条", n, len(stats))
		}
		for i, s := range stats {
			want := fmt.Sprintf("event poller %d", i)
			if s.Name != want || s.FdCount != 1 || s.Load != 0 || s.Delay != 0 {
				t.Fatalf("n=%d 第 %d 项 = %+v，想要名字 %q、fd_count 1、load 0、delay 0", n, i, s, want)
			}
		}
	}
}

// TestNewPool_workPrefix 覆盖：工作线程分组的名字前缀。
func TestNewPool_workPrefix(t *testing.T) {
	p := NewPool(2, WorkPollerPrefix)
	if got := p.Groups()[1].Name(); got != "work poller 1" {
		t.Fatalf("名字 = %q", got)
	}
}

// TestNewPool_nonPositiveUsesCPUCount 覆盖：n 为 0 或负数时取逻辑 CPU 数（官方版 -t 的默认值）。
func TestNewPool_nonPositiveUsesCPUCount(t *testing.T) {
	for _, n := range []int{0, -1, -100} {
		if got := NewPool(n, EventPollerPrefix).Size(); got != runtime.NumCPU() {
			t.Fatalf("n=%d 得到 %d 个分组，想要 %d", n, got, runtime.NumCPU())
		}
	}
}

// TestGroup_trackRelease 覆盖：登记加一、撤销减一、重复撤销只生效一次、fd_count 不会成负数。
func TestGroup_trackRelease(t *testing.T) {
	p := newTestPool(1)
	g := p.Groups()[0]
	r1, r2 := g.Track(), g.Track()
	if got := g.Stat().FdCount; got != 3 {
		t.Fatalf("两次登记后 fd_count = %d，想要 3", got)
	}
	r1()
	r1()
	r1()
	if got := g.Stat().FdCount; got != 2 {
		t.Fatalf("重复撤销后 fd_count = %d，想要 2", got)
	}
	r2()
	if got := g.Stat().FdCount; got != 1 {
		t.Fatalf("全部撤销后 fd_count = %d，想要 1", got)
	}
}

// TestPool_assignEven 覆盖：1000 条连接挂到 6 个分组后，每组的数量差不超过 1；关闭后回落到初始值。
func TestPool_assignEven(t *testing.T) {
	p := newTestPool(6)
	var releases []func()
	for range 1000 {
		releases = append(releases, p.Assign().Track())
	}
	lo, hi := uint64(1<<63), uint64(0)
	for _, s := range p.Snapshot() {
		lo, hi = min(lo, s.FdCount), max(hi, s.FdCount)
	}
	if hi-lo > 1 {
		t.Fatalf("分布不均：最少 %d，最多 %d", lo, hi)
	}
	for _, r := range releases {
		r()
	}
	for _, s := range p.Snapshot() {
		if s.FdCount != 1 {
			t.Fatalf("连接全部关闭后 %s 的 fd_count = %d，想要 1", s.Name, s.FdCount)
		}
	}
}

// TestPool_assignPrefersLeastLoaded 覆盖：某个分组已经有很多连接时，新连接挑别的分组。
func TestPool_assignPrefersLeastLoaded(t *testing.T) {
	p := newTestPool(3)
	for range 10 {
		p.Groups()[0].Track()
		p.Groups()[1].Track()
	}
	for range 5 {
		if g := p.Assign(); g != p.Groups()[2] {
			t.Fatalf("应当挑最空的分组 2，实际挑了 %s", g.Name())
		}
	}
}

// TestPool_assignSingleGroup 覆盖：只有一个分组时永远挑它。
func TestPool_assignSingleGroup(t *testing.T) {
	p := newTestPool(1)
	for range 5 {
		if p.Assign() != p.Groups()[0] {
			t.Fatal("只有一个分组，必须挑它")
		}
	}
}

// TestPool_trackListener 覆盖：监听端口在每个分组里各算 1 个，撤销一次回落，重复撤销无副作用。
func TestPool_trackListener(t *testing.T) {
	p := newTestPool(4)
	r := p.TrackListener()
	r2 := p.TrackListener()
	for _, s := range p.Snapshot() {
		if s.FdCount != 3 {
			t.Fatalf("%s 的 fd_count = %d，想要 3", s.Name, s.FdCount)
		}
	}
	r()
	r()
	for _, s := range p.Snapshot() {
		if s.FdCount != 2 {
			t.Fatalf("撤销一个监听后 %s 的 fd_count = %d，想要 2", s.Name, s.FdCount)
		}
	}
	r2()
}

// TestGroup_loadRisesAndFalls 覆盖：忙了半个窗口以内的时长后 load 上升，窗口滑过之后回到 0。
func TestGroup_loadRisesAndFalls(t *testing.T) {
	p, clk := newClockPool(1)
	g := p.Groups()[0]
	done := g.Begin()
	clk.Advance(500 * time.Millisecond)
	done()
	if got := g.Stat().Load; got < 20 || got > 30 {
		t.Fatalf("忙 500ms 后 load = %d，想要约 25", got)
	}
	clk.Advance(loadWindow + bucketSpan)
	if got := g.Stat().Load; got != 0 {
		t.Fatalf("窗口滑过后 load = %d，想要 0", got)
	}
}

// TestGroup_loadMonotonic 覆盖：忙得越久 load 越高。
func TestGroup_loadMonotonic(t *testing.T) {
	prev := -1
	for _, busy := range []time.Duration{0, 100 * time.Millisecond, 400 * time.Millisecond, time.Second, 5 * time.Second} {
		p, clk := newClockPool(1)
		g := p.Groups()[0]
		done := g.Begin()
		clk.Advance(busy)
		done()
		got := g.Stat().Load
		if got < prev {
			t.Fatalf("忙 %v 时 load = %d，比更短的忙（%d）还低", busy, got, prev)
		}
		prev = got
	}
	if prev != 100 {
		t.Fatalf("忙 5 秒（超过窗口）应当是 100，实际 %d", prev)
	}
}

// TestGroup_inflightCountsAndDelay 覆盖：没结束的忙也计入 load，delay 是最久那段忙已持续的毫秒数；结束后 delay 归 0。
func TestGroup_inflightCountsAndDelay(t *testing.T) {
	p, clk := newClockPool(1)
	g := p.Groups()[0]
	done := g.Begin()
	clk.Advance(200 * time.Millisecond)
	done2 := g.Begin()
	clk.Advance(300 * time.Millisecond)
	s := g.Stat()
	if s.Delay != 500 {
		t.Fatalf("delay = %d，想要 500", s.Delay)
	}
	if s.Load <= 0 {
		t.Fatalf("有未结束的忙时 load = %d，应当大于 0", s.Load)
	}
	done()
	if got := g.Stat().Delay; got != 300 {
		t.Fatalf("最久的一段结束后 delay = %d，想要 300", got)
	}
	done2()
	done2()
	if got := g.Stat().Delay; got != 0 {
		t.Fatalf("全部结束后 delay = %d，想要 0", got)
	}
}

// TestGroup_overlapCappedAt100 覆盖：很多段忙同时进行，load 最多是 100。
func TestGroup_overlapCappedAt100(t *testing.T) {
	p, clk := newClockPool(1)
	g := p.Groups()[0]
	for range 10 {
		g.Begin()
	}
	clk.Advance(time.Second)
	if got := g.Stat().Load; got != 100 {
		t.Fatalf("load = %d，想要 100", got)
	}
}

// TestGroup_busyAcrossBuckets 覆盖：一段忙跨过多个格子时，总时长不丢不多。
func TestGroup_busyAcrossBuckets(t *testing.T) {
	p, clk := newClockPool(1)
	g := p.Groups()[0]
	clk.Advance(37 * time.Millisecond) // 让起点不在格子边界上
	done := g.Begin()
	clk.Advance(1000 * time.Millisecond)
	done()
	if got := g.Stat().Load; got < 48 || got > 55 {
		t.Fatalf("忙 1s、窗口约 2s，load = %d，想要约 50", got)
	}
}

// TestStat_map 覆盖：响应里要用的四个键名和类型。
func TestStat_map(t *testing.T) {
	m := Stat{Name: "event poller 0", FdCount: 10, Load: 3, Delay: 4}.Map()
	if len(m) != 4 || m["name"] != "event poller 0" || m["fd_count"] != uint64(10) || m["load"] != 3 || m["delay"] != 4 {
		t.Fatalf("Map = %#v", m)
	}
}

// TestPool_data 覆盖：Data 的条数和顺序与分组一致。
func TestPool_data(t *testing.T) {
	p := newTestPool(3)
	data := p.Data()
	if len(data) != 3 || data[2]["name"] != "event poller 2" {
		t.Fatalf("Data = %#v", data)
	}
}

// TestPool_concurrent 覆盖：多个 goroutine 同时登记、撤销、忙闲、取快照，配合 -race 检查数据竞争。
func TestPool_concurrent(t *testing.T) {
	p := NewPool(4, EventPollerPrefix)
	stop := make(chan struct{})
	var snap sync.WaitGroup
	snap.Add(1)
	go func() {
		defer snap.Done()
		for {
			select {
			case <-stop:
				return
			default:
				p.Data()
			}
		}
	}()
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				g := p.Assign()
				release := g.Track()
				done := g.Begin()
				done()
				release()
			}
		}()
	}
	wg.Wait()
	close(stop)
	snap.Wait()
	for _, s := range p.Snapshot() {
		if s.FdCount != 1 {
			t.Fatalf("全部结束后 %s 的 fd_count = %d，想要 1", s.Name, s.FdCount)
		}
	}
}
