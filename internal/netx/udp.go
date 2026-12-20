package netx

import (
	"errors"
	"log/slog"
	"maps"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/stat"
)

const (
	// maxDatagram 是单个 UDP 包的最大长度（IPv4/IPv6 上限），收包缓冲按它分配，保证不会把大包截断。
	maxDatagram = 65535
	// DefaultManageInterval 是 UDP 会话超时检查的间隔，和官方版 UdpServer 的管理定时器（2 秒）一致。
	DefaultManageInterval = 2 * time.Second
	// maxReadErrors 是连续读错误的上限，超过就认为套接字坏了，退出收包循环，避免空转占满 CPU。
	maxReadErrors = 100
)

// UDPSession 是按对端地址区分的一个 UDP 会话：同一个对端的所有数据包属于同一个会话。
type UDPSession struct {
	ID     string
	peer   net.Addr
	pc     net.PacketConn
	last   atomic.Int64 // 最近一次收到数据的时间（UnixNano）
	remove func()       // 注销登记表里的记录
}

// Peer 返回对端地址。
func (s *UDPSession) Peer() net.Addr { return s.peer }

// Send 向这个会话的对端发送一个数据包。
func (s *UDPSession) Send(p []byte) (int, error) { return s.pc.WriteTo(p, s.peer) }

// UDPOptions 是 UDP 服务的参数。
type UDPOptions struct {
	Kind           string
	SessionTimeout time.Duration // 会话超时：多久没收到数据就销毁，0 表示不超时
	ManageInterval time.Duration // 超时检查间隔，0 表示用 DefaultManageInterval
	OnClose        func(*UDPSession)
}

// UDPServer 是 UDP 服务：为每个对端地址建一个会话，收到的包按会话交给处理函数。
type UDPServer struct {
	reg     *Registry
	opts    UDPOptions
	handler func(s *UDPSession, data []byte)

	mu       sync.Mutex
	pc       net.PacketConn
	closed   bool
	sessions map[string]*UDPSession
	done     chan struct{}
	wg       sync.WaitGroup
}

// NewUDPServer 创建 UDP 服务。handler 在收包循环里同步调用（同一个套接字上的包按到达顺序处理），
// data 只在调用期间有效，要保留请自己拷贝。
func NewUDPServer(reg *Registry, opts UDPOptions, handler func(s *UDPSession, data []byte)) *UDPServer {
	if opts.ManageInterval <= 0 {
		opts.ManageInterval = DefaultManageInterval
	}
	return &UDPServer{
		reg: reg, opts: opts, handler: handler,
		sessions: map[string]*UDPSession{}, done: make(chan struct{}),
	}
}

// Serve 循环收包，直到 Close 被调用（返回 nil）或套接字连续出错。
func (s *UDPServer) Serve(pc net.PacketConn) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return net.ErrClosed
	}
	s.pc = pc
	defer s.reg.Stats.Track(stat.UdpServer, stat.Socket)()
	if s.opts.SessionTimeout > 0 {
		s.wg.Add(1)
		go s.manage()
	}
	s.mu.Unlock()
	buf := make([]byte, maxDatagram)
	errCount := 0
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if s.isClosed() || errors.Is(err, net.ErrClosed) {
				return nil
			}
			errCount++
			slog.Warn("UDP 收包出错", "err", ErrText(err))
			if errCount >= maxReadErrors {
				return err
			}
			continue
		}
		errCount = 0
		s.dispatch(pc, addr, buf[:n])
	}
}

// dispatch 找到（或新建）对端对应的会话，刷新活跃时间，再把数据交给处理函数。
func (s *UDPServer) dispatch(pc net.PacketConn, addr net.Addr, data []byte) {
	sess := s.session(pc, addr)
	if sess == nil {
		return
	}
	sess.last.Store(time.Now().UnixNano())
	s.handler(sess, data)
}

// session 返回对端地址对应的会话，没有就新建并登记；服务已关闭时返回 nil。
func (s *UDPServer) session(pc net.PacketConn, addr net.Addr) *UDPSession {
	key := addr.String()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	if sess, ok := s.sessions[key]; ok {
		return sess
	}
	sess := &UDPSession{peer: addr, pc: pc}
	info := SessionInfo{Kind: s.opts.Kind, Proto: UDP, CreatedAt: time.Now()}
	info.LocalIP, info.LocalPort = splitAddr(pc.LocalAddr())
	info.PeerIP, info.PeerPort = splitAddr(addr)
	sess.ID, sess.remove = s.reg.Add(info, rawFD(pc), func() { s.drop(key, sess) })
	s.sessions[key] = sess
	return sess
}

// drop 销毁一个会话：从会话表和登记表移除，并通知 OnClose。重复调用只有第一次有效。
func (s *UDPServer) drop(key string, sess *UDPSession) {
	s.mu.Lock()
	cur, ok := s.sessions[key]
	if ok && cur == sess {
		delete(s.sessions, key)
	} else {
		ok = false
	}
	s.mu.Unlock()
	if !ok {
		return
	}
	sess.remove()
	if s.opts.OnClose != nil {
		s.opts.OnClose(sess)
	}
}

// manage 定时检查会话超时：超过 SessionTimeout 没收到数据的会话被销毁。
func (s *UDPServer) manage() {
	defer s.wg.Done()
	t := time.NewTicker(s.opts.ManageInterval)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case now := <-t.C:
			s.expire(now)
		}
	}
}

// expire 销毁所有在 now 之前已经超时的会话。
func (s *UDPServer) expire(now time.Time) {
	limit := now.Add(-s.opts.SessionTimeout).UnixNano()
	type victim struct {
		key  string
		sess *UDPSession
	}
	var victims []victim
	s.mu.Lock()
	for k, sess := range s.sessions {
		if sess.last.Load() < limit {
			victims = append(victims, victim{k, sess})
		}
	}
	s.mu.Unlock()
	for _, v := range victims {
		s.drop(v.key, v.sess)
	}
}

// isClosed 返回服务是否已经关闭。
func (s *UDPServer) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Close 关闭套接字、销毁所有会话并等待后台任务结束。可以重复调用。
func (s *UDPServer) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	pc := s.pc
	rest := maps.Clone(s.sessions)
	s.mu.Unlock()
	close(s.done)
	var err error
	if pc != nil {
		err = pc.Close()
	}
	for k, sess := range rest {
		s.drop(k, sess)
	}
	s.wg.Wait()
	return err
}
