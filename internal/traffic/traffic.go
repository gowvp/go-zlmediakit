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

func (c *Counter) In(n int) {
	if c != nil && n > 0 {
		c.inbound.Add(uint64(n))
	}
}
func (c *Counter) Out(n int) {
	if c != nil && n > 0 {
		c.outbound.Add(uint64(n))
	}
}
func (c *Counter) Close() {
	if c == nil {
		return
	}
	c.owner.close(c)
}

type entry struct {
	key               Key
	generation        string
	created, updated  time.Time
	active            map[*Counter]struct{}
	inbound, outbound uint64
	idle              *list.Element
}

type Tracker struct {
	mu          sync.Mutex
	epoch       string
	seq         uint64
	streams     map[Key]*entry
	idle        list.List
	now         func() time.Time
	retention   time.Duration
	maxRetained int
	evictions   uint64
}

func New() *Tracker {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return &Tracker{epoch: hex.EncodeToString(b[:]), streams: make(map[Key]*entry), now: time.Now, retention: Retention, maxRetained: MaxRetained}
}

func (t *Tracker) Open(key Key) *Counter {
	if t == nil || key.App == "" || key.Stream == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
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
	e.updated = now
	return c
}

func (t *Tracker) close(c *Counter) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := c.entry
	if _, ok := e.active[c]; !ok {
		return
	}
	delete(e.active, c)
	e.inbound += c.inbound.Load()
	e.outbound += c.outbound.Load()
	e.updated = t.now()
	if len(e.active) == 0 {
		e.idle = t.idle.PushBack(e)
	}
	t.prune(e.updated)
}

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
	CreatedAt, UpdatedAt        int64
	InboundBytes, OutboundBytes uint64
	ActiveSessions              int
}
type Snapshot struct {
	Epoch     string
	SampledAt int64
	Evictions uint64
	Data      []Sample
}

func (t *Tracker) Snapshot() Snapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.prune(now)
	out := Snapshot{Epoch: t.epoch, SampledAt: now.UnixMilli(), Evictions: t.evictions, Data: make([]Sample, 0, len(t.streams))}
	for _, e := range t.streams {
		s := Sample{Key: e.key, Generation: e.generation, CreatedAt: e.created.UnixMilli(), UpdatedAt: e.updated.UnixMilli(), InboundBytes: e.inbound, OutboundBytes: e.outbound, ActiveSessions: len(e.active)}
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
