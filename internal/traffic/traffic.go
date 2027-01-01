// Package traffic keeps cumulative, directional protocol bytes by stream.
// Per-connection counters have no shared hot lock. Closing a connection transfers
// its counters into the stream's retained totals, making short sessions visible.
package traffic

import (
	"container/list"
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const Retention = 24 * time.Hour
const MaxRetained = 65536

type Key struct{ Vhost, App, Stream string }

type Counter struct {
	inbound  atomic.Uint64
	outbound atomic.Uint64
	owner    *Tracker
	entry    *entry
}

// In 增加成功接收的方向字节，未启用或已关闭时立即返回。
func (c *Counter) In(n int) {
	if c != nil && n > 0 && !c.owner.stopped.Load() {
		c.inbound.Add(uint64(n))
	}
}

// Out 增加成功写出的方向字节，计数仅写当前连接。
func (c *Counter) Out(n int) {
	if c != nil && n > 0 && !c.owner.stopped.Load() {
		c.outbound.Add(uint64(n))
	}
}

// Close 在连接结束时归并累计字节；重复关闭由归并表保证幂等。
func (c *Counter) Close() {
	if c == nil {
		return
	}
	c.owner.close(c)
}

type entry struct {
	key               Key
	generation        string
	lifecycle         uint64
	created, updated  time.Time
	active            map[*Counter]struct{}
	inbound, outbound uint64
	idle              *list.Element
}

type Tracker struct {
	mu          sync.Mutex
	stopped     atomic.Bool
	epoch       string
	fresh       bool
	seq         uint64
	streams     map[Key]*entry
	idle        list.List
	now         func() time.Time
	retention   time.Duration
	maxRetained int
	evictions   uint64
}

// New 创建唯一统计周期，流表只在功能开启后分配。
func New() *Tracker {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return &Tracker{epoch: hex.EncodeToString(b[:]), fresh: true, streams: make(map[Key]*entry), now: time.Now, retention: Retention, maxRetained: MaxRetained}
}

// Open 按源流标识注册一条连接并返回独立计数器。
func (t *Tracker) Open(key Key) *Counter {
	if t == nil || key.App == "" || key.Stream == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped.Load() {
		return nil
	}
	now := t.now()
	t.prune(now)
	e := t.streams[key]
	if e == nil {
		t.seq++
		e = &entry{key: key, generation: strconv.FormatUint(t.seq, 10), created: now, updated: now, active: make(map[*Counter]struct{})}
		t.streams[key] = e
	}
	if e.idle != nil {
		t.idle.Remove(e.idle)
		e.idle = nil
	}
	c := &Counter{owner: t, entry: e}
	e.active[c] = struct{}{}
	e.lifecycle++
	e.updated = now
	return c
}

// close 把已结束连接的计数转入持久的当期累计，关闭后短会话仍可查询。
func (t *Tracker) close(c *Counter) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped.Load() {
		return
	}
	e := c.entry
	if _, ok := e.active[c]; !ok {
		return
	}
	delete(e.active, c)
	e.lifecycle++
	e.inbound += c.inbound.Load()
	e.outbound += c.outbound.Load()
	e.updated = t.now()
	if len(e.active) == 0 {
		e.idle = t.idle.PushBack(e)
	}
	t.prune(e.updated)
}

// prune 优先淘汰失效或超过上限的无连接流，活跃流不淘汰。
func (t *Tracker) prune(now time.Time) {
	for t.idle.Len() > 0 {
		n := t.idle.Front()
		e := n.Value.(*entry)
		if now.Sub(e.updated) < t.retention && t.idle.Len() <= t.maxRetained {
			return
		}
		t.idle.Remove(n)
		delete(t.streams, e.key)
		t.evictions++
	}
}

type Sample struct {
	Key                         Key
	Generation                  string
	Lifecycle                   uint64 // 内部生命周期版本，不进入外部 JSON。
	CreatedAt, UpdatedAt        int64
	InboundBytes, OutboundBytes uint64
	ActiveSessions              int
}
type Snapshot struct {
	Enabled    bool
	FreshEpoch bool // 是否尚未收到本统计周期首次成功回调的确认。
	Epoch      string
	SampledAt  int64
	Evictions  uint64
	Data       []Sample
}

// Snapshot 得到所有活跃与已结束连接的流累计快照，不重置计数。
func (t *Tracker) Snapshot() Snapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped.Load() {
		return Snapshot{}
	}
	now := t.now()
	t.prune(now)
	out := Snapshot{Enabled: true, FreshEpoch: t.fresh, Epoch: t.epoch, SampledAt: now.UnixMilli(), Evictions: t.evictions, Data: make([]Sample, 0, len(t.streams))}
	for _, e := range t.streams {
		s := Sample{Key: e.key, Generation: e.generation, Lifecycle: e.lifecycle, CreatedAt: e.created.UnixMilli(), UpdatedAt: e.updated.UnixMilli(), InboundBytes: e.inbound, OutboundBytes: e.outbound, ActiveSessions: len(e.active)}
		if len(e.active) > 0 {
			s.UpdatedAt = now.UnixMilli()
		}
		for c := range e.active {
			s.InboundBytes += c.inbound.Load()
			s.OutboundBytes += c.outbound.Load()
		}
		out.Data = append(out.Data, s)
	}
	return out
}

// acknowledge 仅成功送达的快照才可回收；任意重连、关闭或计数变化均保留到下次上报。
func (t *Tracker) acknowledge(snap Snapshot) []Key {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped.Load() || !snap.Enabled || snap.Epoch != t.epoch {
		return nil
	}
	t.fresh = false
	var removed []Key
	for _, row := range snap.Data {
		e := t.streams[row.Key]
		if row.ActiveSessions != 0 || e == nil || e.idle == nil || len(e.active) != 0 ||
			e.generation != row.Generation || e.lifecycle != row.Lifecycle ||
			e.inbound != row.InboundBytes || e.outbound != row.OutboundBytes {
			continue
		}
		t.idle.Remove(e.idle)
		e.idle = nil
		delete(t.streams, row.Key)
		removed = append(removed, row.Key)
	}
	return removed
}

// stop 标记旧周期不可用并立即解除全表引用。仍在使用的连接计数对象随连接回收。
func (t *Tracker) stop() {
	t.stopped.Store(true)
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, e := range t.streams {
		clear(e.active)
		e.idle = nil
	}
	clear(t.streams)
	t.idle.Init()
}

// Writer 给 HTTP 响应提供可选写入计数；关闭时不设置回调，不包裹正常响应流。
func (c *Counter) Writer() func(int) {
	if c == nil {
		return nil
	}
	return c.Out
}
