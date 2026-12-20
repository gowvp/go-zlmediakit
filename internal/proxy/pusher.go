package proxy

import (
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/stat"
)

const (
	// 首次重试等两秒，此后按连续失败次数递增，到一分钟后不再加长。
	pushRetryMin  = 2 * time.Second
	pushRetryStep = 3 * time.Second
	pushRetryMax  = time.Minute
)

// PushOptions 保存请求里的源和目标；任务键使用原始地址，不重新编码参数。
type PushOptions struct {
	Schema         string
	Tuple          media.MediaTuple
	URL            string
	Retry, RTPType int
	Timeout        time.Duration
}

// PushSession 每次重连都独占握手回调和统计，避免上一条连接的状态污染新会话。
type PushSession struct {
	PushOptions
	Source    *media.Source
	Published func()
	Counter   *PushCounter
}

// PushFunc 由外层选择具体协议，代理包不依赖使用它的 RTMP 和 RTSP 客户端。
type PushFunc func(context.Context, PushSession) error

// PushCounter 供推流和拉流连接分别计数，对齐官方 Socket 首次查询才启用统计的行为。
type PushCounter struct {
	stats  *stat.Registry
	active atomic.Pointer[media.BytesSpeed]
}

// Add 只统计实际收发的字节，首次查询前不分配统计器。
func (c *PushCounter) Add(n int) {
	if c != nil && n > 0 {
		if b := c.active.Load(); b != nil {
			b.Add(uint64(n))
		}
	}
}

// snapshot 第一次查看时开启计数，因此首个快照总是零。
func (c *PushCounter) snapshot() (uint64, uint64) {
	if b := c.active.Load(); b != nil {
		return b.Speed(), b.Total()
	}
	c.active.CompareAndSwap(nil, media.NewBytesSpeed(nil))
	return 0, 0
}

type pushConn struct {
	net.Conn
	counter *PushCounter
}

// Track 包装实际发送的连接，让统计包括协议头和控制报文。
func (c *PushCounter) Track(conn net.Conn) net.Conn {
	if c == nil {
		return conn
	}
	return pushConn{netx.TrackClient(conn, c.stats), c}
}

// Write 只累加底层接受的字节数，部分写入时保留原始错误。
func (c pushConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.counter.Add(n)
	return n, err
}

// PusherManager 在同一把锁下维护任务归属和可查询状态，不在锁内执行网络操作。
type PusherManager struct {
	ctx   context.Context
	media *media.Registry
	push  PushFunc
	mu    sync.Mutex
	tasks map[string]*pushTask
}

type pushTask struct {
	opt     PushOptions
	key     string
	source  *media.Source
	ctx     context.Context
	cancel  context.CancelFunc
	ready   chan error
	started time.Time
	live    uint64
	retries int
	status  int
	counter *PushCounter
}

// NewPusherManager 绑定进程生命周期，关服时连同握手和等待重试的任务一起取消。
func NewPusherManager(ctx context.Context, r *media.Registry, run PushFunc) *PusherManager {
	m := &PusherManager{ctx: ctx, media: r, push: run, tasks: make(map[string]*pushTask)}
	unsub := r.Changed.Subscribe(m.changed)
	context.AfterFunc(ctx, unsub)
	return m
}

// changed 按源对象而非流名判断，避免同名流重建后误删新任务。注销只扫描当前任务，复杂度 O(n)。
func (m *PusherManager) changed(e media.ChangedEvent) {
	if e.Regist {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, t := range m.tasks {
		if t.source == e.Source {
			delete(m.tasks, key)
			t.cancel()
		}
	}
}

// Add 先确认源存在，再按目标地址去重。首次请求等待发布确认，重复请求直接返回已有键。
func (m *PusherManager) Add(req context.Context, o PushOptions) (string, error) {
	key := fmt.Sprintf("%s/%s/%x", o.Schema, o.Tuple.ShortURL(), md5.Sum([]byte(o.URL)))
	m.mu.Lock()
	src := m.media.Find(o.Schema, o.Tuple.Vhost, o.Tuple.App, o.Tuple.Stream)
	if src == nil {
		m.mu.Unlock()
		return "", errors.New("can not find the source stream")
	}
	if m.tasks[key] != nil {
		m.mu.Unlock()
		return key, nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	t := &pushTask{opt: o, key: key, source: src, ctx: ctx, cancel: cancel, ready: make(chan error, 1), status: 1, counter: new(PushCounter)}
	m.tasks[key] = t
	m.mu.Unlock()
	go m.run(t)
	select {
	case err := <-t.ready:
		return key, err
	case <-req.Done():
		m.remove(t)
		return "", req.Err()
	case <-ctx.Done():
		select {
		case err := <-t.ready:
			return key, err
		default:
			return "", ctx.Err()
		}
	}
}

// Delete 先释放键再取消连接，删除不存在的任务返回 false。
func (m *PusherManager) Delete(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.tasks[key]
	if t == nil {
		return false
	}
	delete(m.tasks, key)
	t.cancel()
	return true
}

// remove 清理退出的任务，旧协程不能删除同名的新任务。
func (m *PusherManager) remove(t *pushTask) {
	m.mu.Lock()
	if m.tasks[t.key] == t {
		delete(m.tasks, t.key)
	}
	m.mu.Unlock()
	t.cancel()
}

// run 首次发布失败直接返回错误，已建连的任务才按连续失败次数重试。
func (m *PusherManager) run(t *pushTask) {
	defer m.remove(t)
	failures := 0
	for t.ctx.Err() == nil {
		ok, err := m.attempt(t)
		m.mu.Lock()
		if !ok && t.retries == 0 {
			if m.tasks[t.key] == t {
				delete(m.tasks, t.key)
			}
			m.mu.Unlock()
			t.ready <- err
			return
		}
		if ok {
			failures = 0
			t.live += uint64(time.Since(t.started) / time.Second)
			t.started = time.Time{}
		} else {
			t.status = 1
		}
		if t.opt.Retry >= 0 && failures >= t.opt.Retry {
			m.mu.Unlock()
			return
		}
		t.retries++
		m.mu.Unlock()
		delay := max(pushRetryMin, min(time.Duration(failures)*pushRetryStep, pushRetryMax))
		failures++
		select {
		case <-t.ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// attempt 只对握手计时，建立成功后取消计时器，让长连接正常运行。
func (m *PusherManager) attempt(t *pushTask) (bool, error) {
	ctx, cancel := context.WithCancelCause(t.ctx)
	defer cancel(nil)
	var timer *time.Timer
	if t.opt.Timeout > 0 {
		timer = time.AfterFunc(t.opt.Timeout, func() { cancel(fmt.Errorf("publish %s timeout", t.opt.Schema)) })
		defer timer.Stop()
	}
	m.mu.Lock()
	t.counter = &PushCounter{stats: m.media.Stats}
	counter := t.counter
	m.mu.Unlock()
	published := false
	ack := func() {
		if timer != nil && !timer.Stop() || ctx.Err() != nil {
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		published = true
		t.status = 0
		t.started = time.Now()
		if t.retries == 0 {
			t.ready <- nil
		}
	}
	err := m.push(ctx, PushSession{PushOptions: t.opt, Source: t.source, Published: ack, Counter: counter})
	if ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	if err == nil && !published {
		err = errors.New("publish failed")
	}
	return published, err
}

// PushInfo 是同一时刻的查询结果，外层决定列表和详情分别输出哪些字段。
type PushInfo struct {
	Key, URL           string
	Src                media.MediaTuple
	Status, Retries    int
	Live, Speed, Total uint64
}

// List 仅为命中的任务启用统计。按键排序保持多目标结果稳定，复杂度 O(n log n)。
func (m *PusherManager) List(key string) []PushInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []PushInfo
	for k, t := range m.tasks {
		if key != "" && key != k {
			continue
		}
		live := t.live
		if !t.started.IsZero() {
			live += uint64(time.Since(t.started) / time.Second)
		}
		speed, total := t.counter.snapshot()
		out = append(out, PushInfo{k, t.opt.URL, t.source.Tuple(), t.status, t.retries, live, speed, total})
	}
	slices.SortFunc(out, func(a, b PushInfo) int { return strings.Compare(a.Key, b.Key) })
	return out
}
