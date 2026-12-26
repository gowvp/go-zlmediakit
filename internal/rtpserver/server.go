package rtpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/stat"
)

// TCP 模式：openRtpServer 的 tcp_mode 参数。
const (
	// TCPModeNone 只收 UDP。
	TCPModeNone = 0
	// TCPModePassive 同一个端口同时收 UDP，并监听 TCP 等对端连进来。
	TCPModePassive = 1
	// TCPModeActive 先收 UDP，之后调用 connectRtpServer 主动连到对端。
	TCPModeActive = 2
)

// connectTimeout 是 TCP 主动模式连接对端的超时时间。
const connectTimeout = 5 * time.Second

// sessionKind 是 RTP 连接在会话列表（getAllSession）里的类型名。
const sessionKind = "RtpSession"

// ErrActiveNeedStream 表示 TCP 主动模式没有指定流 ID。
var ErrActiveNeedStream = errors.New("tcp主动模式时必需指定流id")

// ErrNotActive 表示在不是 TCP 主动模式的服务上调用了连接。
var ErrNotActive = errors.New("仅支持tcp主动模式")

// Params 是创建一个收流服务的参数，对应 openRtpServer 的各个请求参数。
type Params struct {
	Port      uint16
	LocalIP   string
	Tuple     media.MediaTuple
	TCPMode   int
	ReusePort bool
	SSRC      uint32
	OnlyTrack int
	Multiplex bool
}

// Server 是一个 RTP 收流服务（官方 RtpServer）：一个 UDP 端口（可选地加同号 TCP 端口），
// 一个流 ID 对应一路流。非多路复用模式下整个服务只收一路流，所有连接共用一个 Process；
// 多路复用模式下按对端地址和 SSRC 区分，每个对端各自建一个 Process。
type Server struct {
	env  *Env
	pool *portPool
	p    Params

	port    uint16
	udpSSRC atomic.Uint32 // 非多路复用时 UDP 收包过滤用的 SSRC
	tcpSSRC atomic.Uint32 // TCP 新连接使用的 SSRC
	startSS uint32        // 创建时的 SSRC，超时回调里原样上报

	mu       sync.Mutex
	closed   bool
	pair     *sockPair
	process  *Process
	udpSrv   *netx.UDPServer
	tcpSrv   *netx.TCPServer
	tcpLn    net.Listener
	rtcpAddr net.Addr
	lastRTCP time.Time
	conns    map[net.Conn]struct{}
	// udpSess 保存多路复用 UDP 会话对应的 session，键是会话 ID。
	udpSess sync.Map
}

// newServer 创建并启动服务，启动失败时已经释放全部资源。
func newServer(env *Env, pool *portPool, p Params) (*Server, error) {
	s := &Server{env: env, pool: pool, p: p, startSS: p.SSRC, conns: map[net.Conn]struct{}{}, lastRTCP: env.now()}
	s.udpSSRC.Store(p.SSRC)
	s.tcpSSRC.Store(p.SSRC)
	if err := s.start(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// start 按官方顺序启动：先绑 UDP 的 RTP 和 RTCP 端口，再按模式建 UDP 收包或多路复用服务，最后建 TCP 监听。
func (s *Server) start() error {
	ctx := context.Background()
	host := bindHost(s.p.LocalIP)
	if err := s.bindUDP(ctx, host); err != nil {
		return err
	}
	if n := s.env.Config.Snapshot().Int("rtp_proxy.udp_recv_socket_buffer"); n > 0 {
		if uc, ok := s.pair.rtp.(*net.UDPConn); ok {
			if err := uc.SetReadBuffer(n); err != nil {
				slog.Debug("设置UDP接收缓冲失败", "err", err)
			}
		}
	}
	if s.p.Tuple.Stream != "" && !s.p.Multiplex {
		s.startSingle()
	} else {
		s.startMultiplex()
	}
	switch s.p.TCPMode {
	case TCPModePassive:
		return s.startTCP(ctx, host)
	case TCPModeActive:
		if s.p.Tuple.Stream == "" {
			return ErrActiveNeedStream
		}
	}
	return nil
}

// bindUDP 绑定 RTP 和 RTCP 两个 UDP 端口。端口为 0 时从端口池随机取一对偶数加一的端口；
// 用户指定端口时绑定失败，错误文字沿用官方（含 libuv 风格的原因）。
func (s *Server) bindUDP(ctx context.Context, host string) error {
	if s.p.Port == 0 {
		pair, err := makeSockPair(ctx, s.pool, host, s.p.ReusePort)
		if err != nil {
			return err
		}
		s.pair = pair
		s.port = portOf(pair.rtp)
		return nil
	}
	listen := netx.ListenUDPPlain
	if s.p.ReusePort {
		listen = netx.ListenUDP
	}
	pair := &sockPair{}
	var err error
	if pair.rtp, err = listen(ctx, host, s.p.Port); err != nil {
		return fmt.Errorf("创建rtp端口 %s:%d 失败:%s", s.p.LocalIP, s.p.Port, netx.ErrText(err))
	}
	if pair.rtcp, err = listen(ctx, host, s.p.Port+1); err != nil {
		pair.release()
		return fmt.Errorf("创建rtcp端口 %s:%d 失败:%s", s.p.LocalIP, s.p.Port+1, netx.ErrText(err))
	}
	s.pair = pair
	s.port = s.p.Port
	return nil
}

// portOf 返回 UDP 套接字绑定的端口。
func portOf(pc net.PacketConn) uint16 {
	if a, ok := pc.LocalAddr().(*net.UDPAddr); ok {
		return uint16(a.Port)
	}
	return 0
}

// startSingle 启动「一个端口一路流」的收流：建共享的 Process，开 RTP 和 RTCP 收包协程。
func (s *Server) startSingle() {
	stats := s.env.Sessions.Stats
	s.pair.rtp = netx.TrackPacket(s.pair.rtp, stats.Track(stat.UdpServer, stat.Socket))
	s.pair.rtcp = netx.TrackPacket(s.pair.rtcp, stats.Track(stat.Socket))
	s.process = newProcess(s.env, s.p.Tuple, OnlyTrack(s.p.OnlyTrack))
	go s.udpLoop(s.pair.rtp)
	go s.rtcpLoop(s.pair.rtcp)
}

// startMultiplex 启动多路复用：RTCP 套接字不再使用，RTP 套接字交给 UDP 会话服务，按对端区分流。
func (s *Server) startMultiplex() {
	closeQuiet(s.pair.rtcp)
	s.pair.rtcp = nil
	srv := netx.NewUDPServer(s.env.Sessions, netx.UDPOptions{Kind: sessionKind, OnClose: s.onUDPSessionClose}, s.onUDPData)
	s.udpSrv = srv
	pc := s.pair.rtp
	go func() {
		if err := srv.Serve(pc); err != nil && !errors.Is(err, net.ErrClosed) {
			slog.Warn("多路复用 UDP 收包退出", "err", err)
		}
	}()
}

// onUDPData 多路复用模式下收到一个 UDP 包：按对端地址找到（或新建）会话再处理，出错就踢掉这个会话。
func (s *Server) onUDPData(us *netx.UDPSession, data []byte) {
	v, ok := s.udpSess.Load(us.ID)
	if !ok {
		v = s.newUDPSession(us)
		s.udpSess.Store(us.ID, v)
	}
	sess := v.(*session)
	if err := sess.onRecv(data); err != nil {
		slog.Warn("RTP UDP 会话出错", "stream", s.p.Tuple.Stream, "err", err)
		s.env.Sessions.Kick(us.ID)
	}
}

// newUDPSession 为一个新的 UDP 对端创建 session。
func (s *Server) newUDPSession(us *netx.UDPSession) *session {
	tuple := s.p.Tuple
	tuple.Stream = "" // 官方版只给 TCP 服务设置流 ID 和 SSRC，UDP 会话一律按第一个包的 SSRC 命名
	sess := newSession(s.env, true, sockInfoOf(s.pair.rtp.LocalAddr(), us.Peer(), us.ID), tuple,
		0, OnlyTrack(s.p.OnlyTrack), nil)
	sess.closeFn = func() { s.env.Sessions.Kick(us.ID) }
	return sess
}

// onUDPSessionClose 多路复用的 UDP 会话结束时清理对应的 session 和它的收流对象。
func (s *Server) onUDPSessionClose(us *netx.UDPSession) {
	if v, ok := s.udpSess.LoadAndDelete(us.ID); ok {
		v.(*session).onClose(io.EOF)
	}
}

// sockInfoOf 把本端和对端地址换成连接信息。
func sockInfoOf(local, peer net.Addr, id string) media.SockInfo {
	lip, lport := splitHostPort(local)
	pip, pport := splitHostPort(peer)
	return media.SockInfo{PeerIP: pip, PeerPort: pport, LocalIP: lip, LocalPort: lport, Identifier: id}
}

// splitHostPort 拆出地址里的 IP 和端口，IPv4 映射地址还原成 IPv4 写法。
func splitHostPort(a net.Addr) (string, uint16) {
	if a == nil {
		return "::", 0
	}
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return "::", 0
	}
	port := ap.Port()
	return ap.Addr().Unmap().String(), port
}

// udpLoop 是非多路复用模式的 UDP 收包循环：SSRC 不符的包丢弃；第一个合格包出现后绑定对端地址，
// 之后别的地址来的包一律丢弃（官方靠 connect 让内核过滤）。
func (s *Server) udpLoop(pc net.PacketConn) {
	// TCP-only 收流时 UDP 监听仍保留，首次真实数据报到来再分配完整缓冲。
	if err := netx.WaitPacket(pc); err != nil && (s.isClosed() || errors.Is(err, net.ErrClosed)) {
		return
	}
	buf := make([]byte, 65535)
	var bound netip.AddrPort
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if s.isClosed() || errors.Is(err, net.ErrClosed) {
				return
			}
			slog.Warn("RTP UDP 收包出错", "err", netx.ErrText(err))
			continue
		}
		data := buf[:n]
		ap, perr := netip.ParseAddrPort(addr.String())
		rtpSSRC, ok := readSSRC(data)
		if perr != nil || !ok || (bound.IsValid() && ap != bound) {
			continue
		}
		if want := s.udpSSRC.Load(); want != 0 && rtpSSRC != want {
			slog.Warn("ssrc mismatched, rtp dropped", "rtp", rtpSSRC, "want", want)
			continue
		}
		bound = ap
		s.onSingleRTP(pc, addr, data, rtpSSRC)
	}
}

// onSingleRTP 把一个合格的 UDP 包交给共享的 Process，出错（鉴权被拒、报文非法）时移除整个服务，
// 否则按 5 秒一次的节奏回 RTCP RR。
func (s *Server) onSingleRTP(pc net.PacketConn, addr net.Addr, data []byte, rtpSSRC uint32) {
	s.process.BindTalkUDP(pc, addr)
	err := s.process.InputRTP(true, sockInfoOf(pc.LocalAddr(), addr, s.p.Tuple.Stream), data)
	if err != nil && !errors.Is(err, errNotRTP) {
		s.process.detach(fmt.Errorf("%w: %s", ErrShutdown, err))
		return
	}
	s.sendRTCP(rtpSSRC, addr, true)
}

// rtcpLoop 接收发送端的 RTCP 包（也用来接收打洞包）：第一次记下对端的 RTCP 地址，解析后交给 Process，
// 再按节奏回 RR。
func (s *Server) rtcpLoop(pc net.PacketConn) {
	// 和 RTP 一样，只延迟分配；RTCP 端口、首包地址学习和回报告逻辑不变。
	if err := netx.WaitPacket(pc); err != nil && (s.isClosed() || errors.Is(err, net.ErrClosed)) {
		return
	}
	buf := make([]byte, 65535)
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if s.isClosed() || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		s.mu.Lock()
		if s.rtcpAddr == nil {
			s.rtcpAddr = addr
		}
		rtcpAddr := s.rtcpAddr
		s.mu.Unlock()
		s.process.OnRTCP(buf[:n])
		s.sendRTCP(s.startSS, rtcpAddr, false)
	}
}

// sendRTCP 最多每 5 秒回一次 RR。没有收到过对端的 RTCP 包时，发到 RTP 对端地址的端口加 1。
func (s *Server) sendRTCP(rtpSSRC uint32, addr net.Addr, fromRTP bool) {
	s.mu.Lock()
	if s.env.now().Sub(s.lastRTCP) < rtcpInterval || s.pair == nil || s.pair.rtcp == nil {
		s.mu.Unlock()
		return
	}
	s.lastRTCP = s.env.now()
	dst, rtcp := s.rtcpAddr, s.pair.rtcp
	s.mu.Unlock()
	if dst == nil {
		ua, ok := addr.(*net.UDPAddr)
		if !ok || !fromRTP {
			return
		}
		dst = &net.UDPAddr{IP: ua.IP, Port: ua.Port + 1, Zone: ua.Zone}
	}
	if _, err := rtcp.WriteTo(s.process.RTCPReceiverReport(rtpSSRC+1, rtpSSRC), dst); err != nil {
		slog.Debug("发送 RTCP RR 失败", "err", err)
	}
}

// startTCP 在 RTP 端口上监听 TCP（被动模式）。
func (s *Server) startTCP(ctx context.Context, host string) error {
	ln, err := netx.ListenTCP(ctx, host, s.port)
	if err != nil {
		return fmt.Errorf("创建rtp端口 %s:%d 失败:%s", s.p.LocalIP, s.port, netx.ErrText(err))
	}
	srv := netx.NewTCPServer(s.env.Sessions, netx.TCPOptions{Kind: sessionKind}, s.serveTCP)
	s.mu.Lock()
	s.tcpLn, s.tcpSrv = ln, srv
	s.mu.Unlock()
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, net.ErrClosed) {
			slog.Warn("RTP TCP 服务退出", "err", err)
		}
	}()
	return nil
}

// serveTCP 处理一条被动接入的 TCP 连接。
func (s *Server) serveTCP(c *netx.Conn) {
	sess := newSession(s.env, false, sockInfoOf(c.LocalAddr(), c.RemoteAddr(), c.ID), s.p.Tuple,
		s.tcpSSRC.Load(), OnlyTrack(s.p.OnlyTrack), s.process)
	if s.process != nil {
		s.process.BindTalkTCP(c)
	}
	sess.closeFn = func() { closeQuiet(c) }
	runConn(c, sess)
}

// runConn 读一条 TCP 连接直到结束：10 秒内还没有合法 RTP 包就当作非法连接断开；连接结束时清理。
func runConn(c io.Reader, sess *session) {
	timer := time.AfterFunc(illegalConnTimeout, func() {
		if sess.illegal() {
			slog.Warn("illegal connection", "stream", sess.tuple.Stream)
			sess.shutdown()
		}
	})
	defer timer.Stop()
	buf := make([]byte, ingestReadBufSize)
	var err error
	for err == nil {
		var n int
		n, err = c.Read(buf)
		if n > 0 {
			if e := sess.onRecv(buf[:n]); e != nil {
				err = e
			}
		}
	}
	sess.onClose(err)
}

// Connect 在 TCP 主动模式下连接对端：用 RTP 端口作为本地端口发起连接，成功后 UDP 套接字不再使用，
// 数据从这条 TCP 连接收。失败时 UDP 继续可用。
func (s *Server) Connect(ctx context.Context, host string, port uint16) error {
	s.mu.Lock()
	pair := s.pair
	s.mu.Unlock()
	if s.p.TCPMode != TCPModeActive || pair == nil || pair.rtp == nil {
		return ErrNotActive
	}
	remote := net.JoinHostPort(host, strconv.Itoa(int(port)))
	conn, err := netx.DialTCPFrom(ctx, s.port, remote, connectTimeout)
	if err != nil {
		slog.Warn("连接到服务器失败", "remote", remote, "err", err)
		return errors.New(netx.ErrText(err))
	}
	slog.Info("连接到服务器成功", "remote", remote)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		closeQuiet(conn)
		return errors.New("服务对象已释放")
	}
	conn = netx.TrackClient(conn, s.env.Sessions.Stats)
	s.conns[conn] = struct{}{}
	rtp := s.pair.rtp
	s.pair.rtp = nil
	s.mu.Unlock()
	closeQuiet(rtp)
	go s.serveActive(conn)
	return nil
}

// serveActive 处理主动连接出去的 TCP 连接，和被动连接一样使用共享的 Process。
func (s *Server) serveActive(conn net.Conn) {
	sess := newSession(s.env, false, sockInfoOf(conn.LocalAddr(), conn.RemoteAddr(), s.p.Tuple.Stream), s.p.Tuple,
		s.tcpSSRC.Load(), OnlyTrack(s.p.OnlyTrack), s.process)
	if s.process != nil {
		s.process.BindTalkTCP(conn)
	}
	sess.closeFn = func() { closeQuiet(conn) }
	runConn(conn, sess)
	s.mu.Lock()
	delete(s.conns, conn)
	s.mu.Unlock()
	closeQuiet(conn)
}

// Port 返回绑定的本地端口。
func (s *Server) Port() uint16 { return s.port }

// SSRC 返回当前的 SSRC：非多路复用时是 UDP 过滤用的那个，否则是 TCP 新连接用的；都没有时是 0。
func (s *Server) SSRC() uint32 {
	if !s.p.Multiplex && s.p.Tuple.Stream != "" {
		return s.udpSSRC.Load()
	}
	if s.p.TCPMode == TCPModePassive || s.p.TCPMode == TCPModeActive {
		return s.tcpSSRC.Load()
	}
	return 0
}

// UpdateSSRC 更新 SSRC：只更新这个服务实际有的那几份（UDP 过滤、TCP 新连接）。
func (s *Server) UpdateSSRC(ssrc uint32) {
	if !s.p.Multiplex && s.p.Tuple.Stream != "" {
		s.udpSSRC.Store(ssrc)
	}
	if s.p.TCPMode == TCPModePassive || s.p.TCPMode == TCPModeActive {
		s.tcpSSRC.Store(ssrc)
	}
}

// Params 返回创建参数，用于列出服务。
func (s *Server) Params() Params { return s.p }

// Process 返回共享的收流对象；多路复用时为 nil。
func (s *Server) Process() *Process { return s.process }

// isClosed 返回服务是否已经关闭。
func (s *Server) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Close 关闭服务：停止收包，关闭所有连接和会话，释放端口。可以重复调用。
func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	pair, udpSrv, tcpSrv, tcpLn, proc := s.pair, s.udpSrv, s.tcpSrv, s.tcpLn, s.process
	conns := s.conns
	s.conns = map[net.Conn]struct{}{}
	s.mu.Unlock()
	if proc != nil {
		proc.cancelInput()
	}
	// 后续服务启动失败时，Serve 协程可能还没接管监听器。先关闭原监听器，再让 TCP 服务清理已接入的连接。
	if tcpLn != nil {
		closeQuiet(tcpLn)
	}
	if tcpSrv != nil {
		closeQuiet(tcpSrv)
	}
	if udpSrv != nil {
		closeQuiet(udpSrv)
	}
	for c := range conns {
		closeQuiet(c)
	}
	if pair != nil && (proc == nil || !proc.keepTalkUDP(pair)) {
		pair.release()
	}
	if proc != nil {
		proc.Close()
	}
}
