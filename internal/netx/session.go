package netx

import (
	"cmp"
	"crypto/tls"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/stat"
)

// SessionInfo 是一个会话对外可见的信息，字段对应官方版 getAllSession 接口里每个会话的内容。
type SessionInfo struct {
	ID        string // 会话 id，格式 "<自增序号>-<套接字 fd>"，和官方版 Session::getIdentifier 一致
	Kind      string // 会话类型，由创建服务的代码给定（官方版是 C++ 类名）
	Proto     Proto
	LocalIP   string
	LocalPort int
	PeerIP    string
	PeerPort  int
	CreatedAt time.Time
}

// regEntry 是登记表里的一条记录：会话信息、创建序号（用来按创建顺序列出）、踢人时要执行的动作。
type regEntry struct {
	info    SessionInfo
	seq     uint64
	kick    func()
	release func()
	keep    bool // 为真时踢人只执行踢人动作，不从表里摘除，由登记方自己决定何时注销
}

// Registry 是会话登记表，所有 TCP/UDP 服务共用一张，用来列出当前会话和按 id 踢人。
// 登记表本身不持有连接，只保存「怎么踢」的函数，所以不影响连接的生命周期。
type Registry struct {
	Stats *stat.Registry // 启动监听前绑定，所有网络服务共享。
	seq   atomic.Uint64
	mu    sync.Mutex
	m     map[string]*regEntry
}

// NewRegistry 创建一张空的会话登记表。
func NewRegistry() *Registry {
	return &Registry{m: map[string]*regEntry{}}
}

// Add 登记一个新会话并返回它的 id 和注销函数。id 由全局自增序号和套接字 fd 拼成，
// 序号保证唯一，所以 fd 被系统复用也不会重复。kick 是踢人时的动作（一般是关闭连接）。
// 注销函数可以重复调用，只有第一次有效。
func (r *Registry) Add(info SessionInfo, fd int, kick func()) (id string, remove func()) {
	return r.add(info, fd, kick, true, false)
}

// Attach 登记一个已经被对象计数统计过的 TCP 连接（比如 TrackListener 接受的 HTTP 连接）：
// 只进会话表，不再重复计入 TcpSession 和 Socket，否则 getStatistic 里的数字会翻倍。
func (r *Registry) Attach(info SessionInfo, fd int, kick func()) (id string, remove func()) {
	return r.add(info, fd, kick, false, false)
}

// AttachKeep 登记一个由登记方自己管理生命周期的会话：和 Attach 一样不重复计数，
// 区别是 Kick 只执行踢人动作、不把会话从表里摘掉，重复踢人也会再次执行动作。
// WebRTC 观看者用它：官方版踢出后会话还会保留一小段时间才消失。
func (r *Registry) AttachKeep(info SessionInfo, fd int, kick func()) (id string, remove func()) {
	return r.add(info, fd, kick, false, true)
}

// add 是 Add、Attach 和 AttachKeep 的共同实现，track 为真时按会话类型计入对象计数，keep 为真时踢人不摘除条目。
// keep 在登记的同一把锁内写入：先登记再另取锁改标记，中间并发的 Kick 会把条目当普通会话摘走，随后取不到条目。
func (r *Registry) add(info SessionInfo, fd int, kick func(), track, keep bool) (id string, remove func()) {
	seq := r.seq.Add(1)
	id = strconv.FormatUint(seq, 10) + "-" + strconv.Itoa(fd)
	info.ID = id
	r.mu.Lock()
	e := &regEntry{info: info, seq: seq, kick: kick, release: func() {}, keep: keep}
	if track && info.Proto == UDP {
		e.release = r.Stats.Track(stat.UdpSession)
	} else if track {
		e.release = r.Stats.Track(stat.TcpSession, stat.Socket)
	}
	r.m[id] = e
	r.mu.Unlock()
	return id, func() { r.take(id) }
}

// take 把会话从登记表里取出；会话已经不在表里时返回 nil。
func (r *Registry) take(id string) *regEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.m[id]
	if e != nil {
		e.release()
	}
	delete(r.m, id)
	return e
}

// Get 按 id 查询会话信息。
func (r *Registry) Get(id string) (SessionInfo, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.m[id]
	if !ok {
		return SessionInfo{}, false
	}
	return e.info, true
}

// List 按创建顺序列出当前所有会话。
func (r *Registry) List() []SessionInfo {
	r.mu.Lock()
	entries := make([]*regEntry, 0, len(r.m))
	for _, e := range r.m {
		entries = append(entries, e)
	}
	r.mu.Unlock()
	slices.SortFunc(entries, func(a, b *regEntry) int { return cmp.Compare(a.seq, b.seq) })
	out := make([]SessionInfo, len(entries))
	for i, e := range entries {
		out[i] = e.info
	}
	return out
}

// Len 返回当前会话数。
func (r *Registry) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.m)
}

// Kick 踢掉指定会话，返回会话是否存在。普通会话踢第二次返回 false，不会重复执行踢人动作；
// AttachKeep 登记的保留会话不会被摘除，每次踢都执行踢人动作并返回 true。
// 踢人动作在锁外执行，避免动作里又去操作登记表造成死锁。
func (r *Registry) Kick(id string) bool {
	r.mu.Lock()
	e := r.m[id]
	if e != nil && e.keep {
		r.mu.Unlock()
		e.kick()
		return true
	}
	r.mu.Unlock()
	if e = r.take(id); e == nil {
		return false
	}
	e.kick()
	return true
}

// rawFD 取连接底层套接字的 fd（Windows 上是句柄值）；取不到（已关闭或不是系统套接字）返回 -1，和官方版 rawFD 一致。
func rawFD(c any) int {
	// TLS 连接本身不提供 SyscallConn。只在读取描述符时看底层连接，业务读写仍使用 TLS。
	if secure, ok := c.(*tls.Conn); ok {
		c = secure.NetConn()
	}
	sc, ok := c.(syscall.Conn)
	if !ok {
		return -1
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return -1
	}
	fd := -1
	if err := rc.Control(func(f uintptr) { fd = int(f) }); err != nil {
		return -1
	}
	return fd
}
