// Package stat 提供 getStatistic 接口用的对象计数：16 个计数器，键名和官方版一致。
//
// 计数器由各个对象在创建时 Track、关闭时调用返回的 release，对应关系如下：
//   - MediaSource：媒体源注册进媒体源表时 +1，注销时 -1。
//   - MultiMediaSourceMuxer：推流对象建立时 +1，销毁时 -1。
//   - TcpServer、UdpServer：监听创建时 +1，关闭时 -1。
//   - TcpSession、UdpSession：连接登记进会话表时 +1，摘除时 -1。
//   - TcpClient：对外连接建立时 +1，关闭时 -1。
//   - Socket：每个监听套接字、每条连接、每个 UDP 套接字各算一个。
//   - FrameImp、Frame、Buffer、BufferRaw、BufferLikeString、BufferList、RtpPacket、RtmpPacket：
//     Go 版没有对应的对象（缓冲区用 []byte，帧和包是普通值），没有任何地方会 Track，数值恒为 0。
package stat

import (
	"slices"
	"sync"
	"sync/atomic"
)

// 官方版 getStatistic 返回的 16 个键。
const (
	MediaSource           = "MediaSource"
	MultiMediaSourceMuxer = "MultiMediaSourceMuxer"
	TcpServer             = "TcpServer"
	TcpSession            = "TcpSession"
	UdpServer             = "UdpServer"
	UdpSession            = "UdpSession"
	TcpClient             = "TcpClient"
	Socket                = "Socket"
	FrameImp              = "FrameImp"
	Frame                 = "Frame"
	Buffer                = "Buffer"
	BufferRaw             = "BufferRaw"
	BufferLikeString      = "BufferLikeString"
	BufferList            = "BufferList"
	RtpPacket             = "RtpPacket"
	RtmpPacket            = "RtmpPacket"
)

// names 是全部计数器名，顺序和官方版 getStatisticJson 里填写的顺序一致。
var names = []string{
	MediaSource, MultiMediaSourceMuxer,
	TcpServer, TcpSession, UdpServer, UdpSession, TcpClient, Socket,
	FrameImp, Frame,
	Buffer, BufferRaw, BufferLikeString, BufferList,
	RtpPacket, RtmpPacket,
}

// Counter 是一个对象计数器，可以被多个 goroutine 同时使用。
type Counter struct {
	n atomic.Int64
}

// Track 登记一个新对象（计数 +1），返回对应的 release：调用它把计数 -1。
// release 可以重复调用，只有第一次生效，所以对象重复关闭不会把计数减多。
func (c *Counter) Track() (release func()) {
	c.n.Add(1)
	var once sync.Once
	return func() { once.Do(func() { c.n.Add(-1) }) }
}

// Count 返回当前存活的对象数，不会返回负数。
func (c *Counter) Count() uint64 {
	return uint64(max(c.n.Load(), 0))
}

// Registry 持有全部计数器。创建之后键集合不再变化，所以读取不需要锁。
// 由 main 创建一个，通过参数传给需要计数的对象。
type Registry struct {
	counters map[string]*Counter
}

// NewRegistry 创建带全部 16 个计数器的注册表。
func NewRegistry() *Registry {
	r := &Registry{counters: make(map[string]*Counter, len(names))}
	for _, n := range names {
		r.counters[n] = &Counter{}
	}
	return r
}

// Counter 按名字取计数器，名字不是官方的 16 个键之一时返回 false。
func (r *Registry) Counter(name string) (*Counter, bool) {
	c, ok := r.counters[name]
	return c, ok
}

// Names 返回全部计数器名（副本），顺序和官方版一致。
func (r *Registry) Names() []string {
	return slices.Clone(names)
}

// Track 一次登记同一生命周期的对象（如 TCP 连接和它的套接字），重复关闭只撤销一次。
// 独立运行的组件没有进程统计表，此时返回空操作。各处只传固定的计数器名。
func (r *Registry) Track(keys ...string) func() {
	if r == nil {
		return func() {}
	}
	for _, key := range keys {
		r.counters[key].n.Add(1)
	}
	return sync.OnceFunc(func() {
		for _, key := range keys {
			r.counters[key].n.Add(-1)
		}
	})
}

// Snapshot 返回全部计数器当前值的副本，给 getStatistic 接口用。
func (r *Registry) Snapshot() map[string]uint64 {
	out := make(map[string]uint64, len(r.counters))
	for n, c := range r.counters {
		out[n] = c.Count()
	}
	return out
}
