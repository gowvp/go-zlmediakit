// Package loadgroup 提供 getThreadsLoad、getWorkThreadsLoad 需要的「负载统计分组」。
//
// 官方版有固定数量的事件线程，接口按线程返回 name、fd_count、load、delay 四项。
// Go 版没有固定线程，用分组代替：-t N 创建 N 个分组，连接建立时挂到某个分组上，
// 接口按分组返回同样的四项，条数等于 N，名字和官方版一致。
//
//   - fd_count：分组里登记的描述符个数。每个分组自带 1 个（官方版线程的唤醒管道），
//     每个监听端口在所有分组里各算 1 个（官方版每个线程都复制一份监听套接字），每条连接只算在它所属的分组里。
//   - load：最近 2 秒里分组处于「忙」的时间占比，0 到 100 的整数。
//   - delay：分组里最久的一段还没结束的忙，已经持续了多少毫秒；没有忙的就是 0。
//
// load、delay 是对官方版线程负载的廉价近似，只保证空闲时接近 0、有负载时上升，数值不要求与官方版一致。
package loadgroup

import (
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// EventPollerPrefix 是事件线程分组的名字前缀，第 i 个分组叫 "event poller i"。
	EventPollerPrefix = "event poller "
	// WorkPollerPrefix 是工作线程分组的名字前缀，第 i 个分组叫 "work poller i"。
	WorkPollerPrefix = "work poller "
	// loadWindow 是计算 load 的滑动窗口长度，和官方版统计窗口（2 秒）一致。
	loadWindow = 2 * time.Second
	// loadBuckets 是窗口切成的格子数；格子越多滑动越平滑，每次采样要扫的格子也越多。
	loadBuckets = 20
	// bucketSpan 是一个格子覆盖的时间。
	bucketSpan = loadWindow / loadBuckets
)

// Stat 是某个分组某一刻的统计，字段含义见包注释。
type Stat struct {
	Name    string
	FdCount uint64
	Load    int
	Delay   int
}

// Map 把统计转成接口响应里数组元素的键值，键名和官方版一致。
func (s Stat) Map() map[string]any {
	return map[string]any{"name": s.Name, "fd_count": s.FdCount, "load": s.Load, "delay": s.Delay}
}

// Group 是一个负载统计分组，可以被多个 goroutine 同时使用。
type Group struct {
	name string
	now  func() time.Time
	fds  atomic.Int64

	mu      sync.Mutex
	busy    map[uint64]time.Time // 还没结束的忙：序号 -> 开始时间
	nextID  uint64
	buckets [loadBuckets]time.Duration // 每个格子里累计的忙时长
	stamps  [loadBuckets]int64         // 每个格子对应的时间片序号，序号对不上说明格子已过期
}

// newGroup 创建一个分组，now 用来注入时钟，测试时可以替换。
func newGroup(name string, now func() time.Time) *Group {
	return &Group{name: name, now: now, busy: map[uint64]time.Time{}}
}

// Name 返回分组名，形如 "event poller 0"。
func (g *Group) Name() string { return g.name }

// Track 登记一个归属本分组的描述符（比如一条连接），返回的 release 把它撤销。
// release 可以重复调用，只有第一次生效，所以连接重复关闭不会把计数减多。
func (g *Group) Track() (release func()) {
	g.fds.Add(1)
	var once sync.Once
	return func() { once.Do(func() { g.fds.Add(-1) }) }
}

// Begin 标记本分组开始忙（比如开始处理一条消息），返回的 done 标记结束。
// done 可以重复调用，只有第一次生效。同一时刻可以有多段忙重叠，load 按各段忙时长相加算，
// 并发越多负载越高，超过 100 的部分截到 100。
func (g *Group) Begin() (done func()) {
	start := g.now()
	g.mu.Lock()
	g.nextID++
	id := g.nextID
	g.busy[id] = start
	g.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { g.end(id, start) }) }
}

// end 结束一段忙：从未结束集合里去掉，并把这段时长按时间片拆开记进对应格子。
func (g *Group) end(id uint64, start time.Time) {
	end := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.busy, id)
	g.addBusy(start, end)
}

// addBusy 把 [from, to) 这段忙时长按格子切开累加。调用方必须持有 g.mu。
func (g *Group) addBusy(from, to time.Time) {
	for from.Before(to) {
		slot := from.UnixNano() / int64(bucketSpan)
		slotEnd := time.Unix(0, (slot+1)*int64(bucketSpan))
		cut := to
		if slotEnd.Before(to) {
			cut = slotEnd
		}
		i := int(slot % loadBuckets)
		if g.stamps[i] != slot {
			g.stamps[i], g.buckets[i] = slot, 0
		}
		g.buckets[i] += cut.Sub(from)
		from = cut
	}
}

// Stat 返回当前统计。还没结束的忙会按「到现在为止」临时计入 load，所以长时间卡住的任务也能让 load 上升。
func (g *Group) Stat() Stat {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	span := windowSpan(now)
	busy := g.windowBusy(now)
	var oldest time.Duration
	for _, start := range g.busy {
		busy += min(now.Sub(start), span)
		oldest = max(oldest, now.Sub(start))
	}
	load := min(int(busy*100/span), 100)
	return Stat{Name: g.name, FdCount: uint64(max(g.fds.Load(), 0)), Load: load, Delay: int(oldest / time.Millisecond)}
}

// windowSpan 返回统计窗口此刻实际覆盖的时长：保留的最老一格的起点到现在。
// 当前格子只过去了一部分，所以比 loadWindow 略短；用它做分母，忙满整个窗口时 load 恰好是 100。
func windowSpan(now time.Time) time.Duration {
	curStart := now.UnixNano() / int64(bucketSpan) * int64(bucketSpan)
	return (loadBuckets-1)*bucketSpan + time.Duration(now.UnixNano()-curStart)
}

// windowBusy 累加最近一个窗口内已经结束的忙时长。调用方必须持有 g.mu。
func (g *Group) windowBusy(now time.Time) time.Duration {
	cur := now.UnixNano() / int64(bucketSpan)
	var sum time.Duration
	for i := range g.buckets {
		if age := cur - g.stamps[i]; age >= 0 && age < loadBuckets {
			sum += g.buckets[i]
		}
	}
	return sum
}

// Pool 是一组分组，创建后分组个数不再变化。由 main 创建，通过参数传给需要登记连接的对象。
type Pool struct {
	groups []*Group
	rr     atomic.Uint64
}

// NewPool 创建 n 个分组，名字是 prefix 加序号。n 不大于 0 时取机器的逻辑 CPU 数，和官方版 -t 的默认值一致。
// 每个分组自带 1 个描述符（官方版线程的唤醒管道）。
func NewPool(n int, prefix string) *Pool {
	return newPool(n, prefix, time.Now)
}

// newPool 是 NewPool 的实现，多了一个可注入的时钟。
func newPool(n int, prefix string, now func() time.Time) *Pool {
	if n <= 0 {
		n = runtime.NumCPU()
	}
	p := &Pool{groups: make([]*Group, n)}
	for i := range p.groups {
		p.groups[i] = newGroup(prefix+strconv.Itoa(i), now)
		p.groups[i].fds.Add(1)
	}
	return p
}

// Size 返回分组个数。
func (p *Pool) Size() int { return len(p.groups) }

// Groups 返回全部分组，顺序和名字里的序号一致。
func (p *Pool) Groups() []*Group { return p.groups }

// Assign 挑一个分组给新连接：描述符最少的优先，并列时轮流挑，这样新连接在分组间分布均匀。
func (p *Pool) Assign() *Group {
	start := int(p.rr.Add(1) % uint64(len(p.groups)))
	best := p.groups[start]
	for i := 1; i < len(p.groups); i++ {
		g := p.groups[(start+i)%len(p.groups)]
		if g.fds.Load() < best.fds.Load() {
			best = g
		}
	}
	return best
}

// TrackListener 登记一个监听端口：在每个分组里各算 1 个描述符，返回的 release 一次撤销全部。
// release 可以重复调用，只有第一次生效。
func (p *Pool) TrackListener() (release func()) {
	releases := make([]func(), len(p.groups))
	for i, g := range p.groups {
		releases[i] = g.Track()
	}
	return func() {
		for _, r := range releases {
			r()
		}
	}
}

// Snapshot 返回全部分组此刻的统计，顺序和分组序号一致。
func (p *Pool) Snapshot() []Stat {
	out := make([]Stat, len(p.groups))
	for i, g := range p.groups {
		out[i] = g.Stat()
	}
	return out
}

// Data 返回接口响应里 data 数组需要的内容，键名和官方版一致。
func (p *Pool) Data() []map[string]any {
	stats := p.Snapshot()
	out := make([]map[string]any, len(stats))
	for i, s := range stats {
		out[i] = s.Map()
	}
	return out
}
