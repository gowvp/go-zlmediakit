package netx

import (
	"errors"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/loadgroup"
	"github.com/gowvp/go-zlmediakit/internal/stat"
)

const (
	// DefaultSendTimeout 是发送超时：对端 10 秒读不走数据就判定发送失败，对应官方版 SEND_TIME_OUT_SEC。
	DefaultSendTimeout = 10 * time.Second
	// acceptBackoffMin、acceptBackoffMax 是 accept 遇到临时错误（比如文件描述符用完）时重试等待的下限和上限。
	acceptBackoffMin = 5 * time.Millisecond
	acceptBackoffMax = time.Second
)

// Conn 是服务端接受到的一条 TCP 连接：在 net.Conn 之上自动刷新空闲超时、给每次写入加发送超时。
type Conn struct {
	net.Conn
	ID   string // 会话 id，和登记表里的一致
	idle time.Duration
	send time.Duration
}

// Read 读数据。每次读之前把读截止时间推到「现在 + 空闲超时」，所以只要对端有数据过来就不会判空闲；
// 空闲超时为 0 表示不限制。
func (c *Conn) Read(p []byte) (int, error) {
	if err := c.prepareRead(); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

// ReadBlock 以相同的空闲期限读取一个可归还的TCP缓冲。
func (c *Conn) ReadBlock(reader TCPBlockReader, pool *TCPReadBlocks) ([]byte, error) {
	if err := c.prepareRead(); err != nil {
		return nil, err
	}
	return reader.Read(pool)
}

// prepareRead 统一标准和共享缓冲读取的空闲截止时间，避免新路径改变超时语义。
func (c *Conn) prepareRead() error {
	if c.idle > 0 {
		return c.Conn.SetReadDeadline(time.Now().Add(c.idle))
	}
	return nil
}

// Write 写数据。每次写之前设置「现在 + 发送超时」的写截止时间，对端长时间不读导致写不出去时返回超时错误。
func (c *Conn) Write(p []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(c.send)); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

// WriteBuffers 在相同发送期限内写一批缓冲。调用方需要独占 buffers 的切片头；
// net.Buffers.WriteTo 会修改切片头而不修改底层媒体数据。裸 TCP 使用系统的聚集写。
func (c *Conn) WriteBuffers(buffers *net.Buffers) (int64, error) {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(c.send)); err != nil {
		return 0, err
	}
	return buffers.WriteTo(c.Conn)
}

// CloseWrite 半关闭：告诉对端本端不会再发数据，但仍可以继续读。底层不支持半关闭时返回 errors.ErrUnsupported。
func (c *Conn) CloseWrite() error {
	hc, ok := c.Conn.(interface{ CloseWrite() error })
	if !ok {
		return errors.ErrUnsupported
	}
	return hc.CloseWrite()
}

// TCPOptions 是 TCP 服务的参数。
type TCPOptions struct {
	Kind        string        // 会话类型，登记到会话信息里
	IdleTimeout time.Duration // 空闲超时，0 表示不限制
	SendTimeout time.Duration // 发送超时，0 表示用 DefaultSendTimeout
	// Groups 是负载统计分组：不为空时，监听端口在每个分组里各登记一个描述符，
	// 每条新连接挂到最空的分组并在关闭时撤销，getThreadsLoad 的 fd_count 由此而来；为空表示不统计。
	Groups *loadgroup.Pool
}

// TCPServer 是 TCP 服务：每接受一条连接就登记会话并起一个 goroutine 调用处理函数，
// 处理函数返回或被踢后连接关闭、会话注销。
type TCPServer struct {
	reg     *Registry
	opts    TCPOptions
	handler func(*Conn)

	mu     sync.Mutex
	ln     net.Listener
	closed bool
	conns  map[net.Conn]struct{}
	wg     sync.WaitGroup
}

// NewTCPServer 创建 TCP 服务。reg 是全进程共用的会话登记表，handler 在每条连接的 goroutine 里运行。
func NewTCPServer(reg *Registry, opts TCPOptions, handler func(*Conn)) *TCPServer {
	if opts.SendTimeout <= 0 {
		opts.SendTimeout = DefaultSendTimeout
	}
	return &TCPServer{reg: reg, opts: opts, handler: handler, conns: map[net.Conn]struct{}{}}
}

// Serve 在监听器上循环接受连接，直到 Close 被调用（返回 nil）或监听器出现不可恢复的错误。
// 临时错误（如文件描述符耗尽）会退避重试而不是退出，避免一个瞬时故障让整个服务停摆。
func (s *TCPServer) Serve(ln net.Listener) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return net.ErrClosed
	}
	s.ln = ln
	defer s.reg.Stats.Track(stat.TcpServer, stat.Socket)()
	s.mu.Unlock()
	if s.opts.Groups != nil {
		defer s.opts.Groups.TrackListener()()
	}

	backoff := time.Duration(0)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if s.isClosed() || errors.Is(err, net.ErrClosed) {
				return nil
			}
			if isTransientAccept(err) {
				backoff = nextBackoff(backoff)
				slog.Warn("accept 临时错误，稍后重试", "err", ErrText(err), "wait", backoff)
				time.Sleep(backoff)
				continue
			}
			return err
		}
		backoff = 0
		s.startConn(conn)
	}
}

// transientAcceptNames 是 accept 时可以重试的 libuv 错误名：文件描述符或内存暂时不够、
// 对端在握手完成前就取消了连接、系统暂时没有可用资源。
var transientAcceptNames = []string{"EMFILE", "ENFILE", "ECONNABORTED", "EAGAIN", "ENOMEM", "ETIMEDOUT"}

// isTransientAccept 判断 accept 的错误是不是临时的、值得退避重试。
func isTransientAccept(err error) bool {
	name, ok := uvName(err)
	return ok && slices.Contains(transientAcceptNames, name)
}

// nextBackoff 计算下一次 accept 重试的等待时间：第一次取下限，之后翻倍，不超过上限。
func nextBackoff(cur time.Duration) time.Duration {
	if cur == 0 {
		return acceptBackoffMin
	}
	return min(cur*2, acceptBackoffMax)
}

// isClosed 返回服务是否已经关闭。
func (s *TCPServer) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// startConn 登记一条新连接并启动它的处理 goroutine。服务已关闭时直接关掉这条连接。
func (s *TCPServer) startConn(raw net.Conn) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = raw.Close() // 尽力清理：服务已关闭，连接不会被处理
		return
	}
	s.conns[raw] = struct{}{}
	s.wg.Add(1)
	s.mu.Unlock()

	local, peer := raw.LocalAddr(), raw.RemoteAddr()
	info := SessionInfo{Kind: s.opts.Kind, Proto: TCP, CreatedAt: time.Now()}
	info.LocalIP, info.LocalPort = splitAddr(local)
	info.PeerIP, info.PeerPort = splitAddr(peer)
	id, remove := s.reg.Add(info, rawFD(raw), func() {
		_ = raw.Close() // 尽力清理：踢人时关闭连接，处理函数会因读写出错而退出
	})
	c := &Conn{Conn: raw, ID: id, idle: s.opts.IdleTimeout, send: s.opts.SendTimeout}
	if s.opts.Groups != nil {
		release := s.opts.Groups.Assign().Track()
		unreg := remove
		remove = func() { release(); unreg() }
	}
	go s.run(c, remove)
}

// run 在连接的 goroutine 里执行处理函数，结束后无论正常、出错还是 panic 都关闭连接并注销会话。
func (s *TCPServer) run(c *Conn, remove func()) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("会话处理函数 panic", "id", c.ID, "panic", r)
		}
		remove()
		_ = c.Conn.Close() // 尽力清理：处理函数已结束，连接可能已被踢掉而关闭
		s.mu.Lock()
		delete(s.conns, c.Conn)
		s.mu.Unlock()
		s.wg.Done()
	}()
	s.handler(c)
}

// Close 停止接受新连接，关闭所有已有连接，并等待所有处理函数退出。可以重复调用。
func (s *TCPServer) Close() error {
	s.mu.Lock()
	s.closed = true
	ln := s.ln
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	var err error
	if ln != nil {
		err = ln.Close()
		if errors.Is(err, net.ErrClosed) {
			err = nil
		}
	}
	for _, c := range conns {
		_ = c.Close() // 尽力清理：连接可能已经被处理函数关闭
	}
	s.wg.Wait()
	return err
}

// splitAddr 把网络地址拆成 IP 和端口；拆不开时返回空 IP 和 0。
func splitAddr(a net.Addr) (string, int) {
	switch v := a.(type) {
	case *net.TCPAddr:
		return v.IP.String(), v.Port
	case *net.UDPAddr:
		return v.IP.String(), v.Port
	}
	return "", 0
}
