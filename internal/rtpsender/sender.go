package rtpsender

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// ErrClosed 表示发送器已经停止。
var ErrClosed = errors.New("rtp sender closed")

// 被动监听超时要用专门的错误文字，通知时保留官方的超时错误码。
var (
	errWaitTCP = errors.New("wait tcp connection timeout")
	errWaitUDP = errors.New("wait udp connection timeout")
)

// frameSink 接收媒体帧并打成 RTP。
type frameSink interface {
	AddTrack(t media.Track) bool
	AddTrackCompleted()
	InputFrame(f media.Frame) bool
	Flush()
}

// Sender 是一路 RTP 外发会话，对应官方 RtpSender。
type Sender struct {
	args Args
	pool *portPool

	mu        sync.Mutex
	sink      frameSink
	connected atomic.Bool
	closed    bool

	udpConn   net.PacketConn
	control   net.PacketConn
	reports   *reports
	udpPeer   net.Addr
	tcpConn   net.Conn
	talk      TalkTransport
	passiveLn net.Listener

	speed     *media.BytesSpeed
	measuring atomic.Bool
	onClose   func(err error)

	stopOnce sync.Once
	stopCh   chan struct{}
}

// NewSender 创建发送器；portRange 来自 rtp_proxy.port_range。
func NewSender(args Args, portRange string) *Sender {
	if args.RtcpTimeoutMs == 0 {
		args.RtcpTimeoutMs = defaultRtcpTimeoutMs
	}
	if args.RtcpSendMs == 0 {
		args.RtcpSendMs = defaultRtcpSendMs
	}
	return &Sender{
		args: args, speed: media.NewBytesSpeed(nil),
		pool:   newPortPool(portRange),
		stopCh: make(chan struct{}),
	}
}

// SetOnClose 设置停止回调，与官方 setOnClose 一致（在独立 goroutine 里触发）。
func (s *Sender) SetOnClose(fn func(err error)) {
	s.mu.Lock()
	s.onClose = fn
	s.mu.Unlock()
}

// Start 按连接类型建立链路，完成后调用 cb(localPort, err)。
func (s *Sender) Start(ctx context.Context, talk TalkTransport, cb func(uint16, error)) {
	go func() {
		port, err := s.start(ctx, talk)
		cb(port, err)
	}()
}

// start 内部根据连接模式启动主动或被动外发。
func (s *Sender) start(ctx context.Context, talk TalkTransport) (uint16, error) {
	if err := s.initSink(); err != nil {
		return 0, err
	}
	var err error
	switch s.args.ConType {
	case ConUDPActive:
		err = s.startUDPActive(ctx)
	case ConUDPPassive:
		return s.startUDPPassive(ctx)
	case ConTCPActive:
		err = s.startTCPActive(ctx)
	case ConTCPPassive:
		return s.startTCPPassive(ctx)
	case ConVoiceTalk:
		if talk == nil || !talk.Acquire() {
			return 0, errors.New("get sock from rtp processor failed")
		}
		s.talk = talk
		s.connected.Store(true)
		return talk.LocalPort(), nil
	default:
		return 0, fmt.Errorf("invalid con type")
	}
	if err != nil {
		return 0, err
	}
	s.onConnected()
	return s.localPort(), nil
}

// usePair 保留已分配的相邻端口，未开启 RTCP 时立即归还，避免重复绑定产生竞争。
func (s *Sender) usePair(pair *sockPair) {
	s.udpConn = pair.rtp
	if s.args.UDPRtcpTimeout {
		s.control = pair.rtcp
	} else {
		_ = pair.rtcp.Close() // 尽力清理：默认不接收报告
	}
}

// startUDPActive 启动 UDP 主动外发客户端。
func (s *Sender) startUDPActive(ctx context.Context) error {
	host := bindHost(s.args.ListenIP)
	if s.args.SrcPort > 0 {
		pc, err := netx.ListenUDP(ctx, host, s.args.SrcPort)
		if err != nil {
			return fmt.Errorf("open udp active client failed on port: %d, err: %s", s.args.SrcPort, netx.ErrText(err))
		}
		s.udpConn = pc
	} else {
		sp, err := allocSockPair(ctx, s.pool, host)
		if err != nil {
			return err
		}
		s.usePair(sp)
	}
	addr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(s.args.DstURL, strconv.Itoa(int(s.args.DstPort))))
	if err != nil {
		return fmt.Errorf("dns resolution failed: %s", s.args.DstURL)
	}
	s.udpPeer = addr
	return nil
}

// startUDPPassive 启动 UDP 被动外发监听服务。
func (s *Sender) startUDPPassive(ctx context.Context) (uint16, error) {
	host := bindHost(s.args.ListenIP)
	delay := time.Duration(s.args.closeDelay()) * time.Millisecond
	if s.args.SrcPort > 0 {
		pc, err := netx.ListenUDP(ctx, host, s.args.SrcPort)
		if err != nil {
			return 0, fmt.Errorf("open udp passive server failed on port: %d, err: %s", s.args.SrcPort, netx.ErrText(err))
		}
		s.udpConn = pc
	} else {
		sp, err := allocSockPair(ctx, s.pool, host)
		if err != nil {
			return 0, err
		}
		s.usePair(sp)
	}
	port := s.localPort()
	timer := time.AfterFunc(delay, func() { s.closeWith(errWaitUDP) })
	buf := make([]byte, 2048)
	go func() {
		defer timer.Stop()
		_, addr, err := s.udpConn.ReadFrom(buf)
		if err != nil || !timer.Stop() {
			return
		}
		s.mu.Lock()
		s.udpPeer = addr
		s.mu.Unlock()
		s.onConnected()
	}()
	return port, nil
}

// startTCPActive 启动 TCP 主动外发客户端连接。
func (s *Sender) startTCPActive(ctx context.Context) error {
	host := bindHost(s.args.ListenIP)
	delay := time.Duration(s.args.closeDelay()) * time.Millisecond
	d := net.Dialer{Timeout: delay, LocalAddr: nil}
	if s.args.SrcPort > 0 {
		d.LocalAddr = &net.TCPAddr{IP: net.ParseIP(host), Port: int(s.args.SrcPort)}
	}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(s.args.DstURL, strconv.Itoa(int(s.args.DstPort))))
	if err != nil {
		return errors.New(netx.ErrText(err))
	}
	s.tcpConn = conn
	return nil
}

// startTCPPassive 启动 TCP 被动外发监听。允许超长：监听器、超时回调和接入连接共用同一个关闭状态。
func (s *Sender) startTCPPassive(ctx context.Context) (uint16, error) {
	host := bindHost(s.args.ListenIP)
	delay := time.Duration(s.args.closeDelay()) * time.Millisecond
	var ln net.Listener
	var err error
	if s.args.SrcPort > 0 {
		ln, err = netx.ListenTCP(ctx, host, s.args.SrcPort)
		if err != nil {
			return 0, fmt.Errorf("open tcp passive server failed on port: %d, err: %s", s.args.SrcPort, netx.ErrText(err))
		}
	} else {
		ln, err = s.listenTCP(ctx, host)
		if err != nil {
			return 0, err
		}
	}
	s.passiveLn = ln
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	timer := time.AfterFunc(delay, func() {
		s.closeWith(errWaitTCP)
	})
	go func() {
		defer timer.Stop()
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		timer.Stop()
		_ = ln.Close() // 尽力清理：每个被动发送任务只接入一条连接
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close() // 尽力清理：超时与连接建立同时发生
			return
		}
		s.tcpConn = conn
		s.mu.Unlock()
		s.onConnected()
	}()
	return port, nil
}

// bindHost 格式化监听地址，为空时使用通配地址。
func bindHost(host string) string {
	if host == "" {
		return "::"
	}
	return host
}

// localPort 返回本地监听或绑定的端口号。
func (s *Sender) localPort() uint16 {
	if s.udpConn != nil {
		if ua, ok := s.udpConn.LocalAddr().(*net.UDPAddr); ok {
			return uint16(ua.Port)
		}
	}
	if s.tcpConn != nil {
		if ta, ok := s.tcpConn.LocalAddr().(*net.TCPAddr); ok {
			return uint16(ta.Port)
		}
	}
	if s.passiveLn != nil {
		if ta, ok := s.passiveLn.Addr().(*net.TCPAddr); ok {
			return uint16(ta.Port)
		}
	}
	return 0
}

// onConnected 在连接成功建立时标记就绪状态。
func (s *Sender) onConnected() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.udpConn != nil && s.args.UDPRtcpTimeout {
		s.startReports()
	}
	s.connected.Store(true)
	if s.tcpConn != nil || s.args.Return != nil {
		go s.readPeer()
	}
}

// listenTCP 从配置的偶数端口池选取监听地址，确保 Docker 暴露的端口可以直接连接。
func (s *Sender) listenTCP(ctx context.Context, host string) (net.Listener, error) {
	for range maxPortRetry {
		pos, err := s.pool.get()
		if err != nil {
			return nil, err
		}
		ln, err := netx.ListenTCP(ctx, host, pos*2)
		if err == nil {
			return ln, nil
		}
	}
	return nil, ErrNoPort
}

// readPeer 读取对端断开事件；指定反向流时还需把同一套接字收到的数据送入收流会话。
func (s *Sender) readPeer() {
	var err error
	if s.args.Return != nil {
		tuple := media.MediaTuple{Vhost: s.args.RecvStreamVhost, App: s.args.RecvStreamApp, Stream: s.args.RecvStreamID}
		err = s.args.Return.ReceiveBack(tuple, s.tcpConn, s.udpConn, s.udpPeer)
	} else {
		if _, err = io.Copy(io.Discard, s.tcpConn); err == nil {
			err = io.EOF
		}
	}
	s.closeWith(err)
}

// InvalidType 让接口层区分参数异常和建连失败，两者在官方响应中的错误码不同。
type InvalidType DataType

// Error 保留官方暴露给客户端的断言全文，包含文件和行号。
func (v InvalidType) Error() string {
	return fmt.Sprintf("Assertion failed: (0, invalid rtp type: %d), function startSend, file /opt/media/ZLMediaKit/src/Rtp/RtpSender.cpp, line 49.", int(v))
}

// initSink 按数据类型初始化 ES 或 PS/TS 数据槽。
func (s *Sender) initSink() error {
	onPkts := func(pkts []*rtp.Packet) { s.flush(pkts) }
	var sink frameSink
	var err error
	switch s.args.DataType {
	case DataPS, DataTS:
		sink, err = newPSSink(s.args, onPkts)
	case DataES:
		sink, err = newESSink(s.args, onPkts)
	default:
		return InvalidType(s.args.DataType)
	}
	if err != nil {
		return err
	}
	s.sink = sink
	return nil
}

// AddTrack 登记轨道。
func (s *Sender) AddTrack(t media.Track) bool {
	if s.args.OnlyAudio && t.Codec().TrackType() == media.TrackVideo {
		return false
	}
	s.mu.Lock()
	sink := s.sink
	s.mu.Unlock()
	if sink == nil {
		return false
	}
	return sink.AddTrack(t)
}

// AddTrackCompleted 轨道加完。
func (s *Sender) AddTrackCompleted() {
	s.mu.Lock()
	if s.sink != nil {
		s.sink.AddTrackCompleted()
	}
	s.mu.Unlock()
}

// InputFrame 输入帧；未连接时不处理。
func (s *Sender) InputFrame(f media.Frame) bool {
	if s.args.OnlyAudio && f.Codec.TrackType() == media.TrackVideo {
		return false
	}
	if !s.connected.Load() {
		return false
	}
	s.mu.Lock()
	sink := s.sink
	s.mu.Unlock()
	if sink == nil {
		return false
	}
	return sink.InputFrame(f)
}

// Flush 刷出编码器缓存。
func (s *Sender) Flush() {
	s.mu.Lock()
	sink := s.sink
	s.mu.Unlock()
	if sink != nil {
		sink.Flush()
	}
}

// flush 将批量 RTP 包发送至远端或对讲通道。
func (s *Sender) flush(pkts []*rtp.Packet) {
	if !s.connected.Load() {
		return
	}
	for _, p := range pkts {
		s.sendPacket(p)
	}
}

// sendPacket 发送单个 RTP 数据包并累计流量统计。
// 允许超长：各传输共用一次发送结果判断、报告处理和计数，顺序不能颠倒。
func (s *Sender) sendPacket(p *rtp.Packet) {
	var off int
	tcp := false
	switch s.args.ConType {
	case ConTCPActive, ConTCPPassive:
		tcp, off = true, 2
	case ConVoiceTalk:
		if s.talk.UDP() {
			tcp, off = false, 4
		} else {
			tcp, off = true, 2
		}
	default:
		off = 4
	}
	data := p.Data[off:]
	var err error
	if s.talk != nil {
		err = s.talk.Send(p.Data, tcp, off)
	} else if tcp && s.tcpConn != nil {
		_, err = s.tcpConn.Write(p.Data[off:])
	} else if s.udpConn != nil && s.udpPeer != nil {
		_, err = s.udpConn.WriteTo(p.Data[off:], s.udpPeer)
	}
	if err != nil {
		s.closeWith(err)
		return
	}
	if s.reports != nil {
		if err := s.reports.sent(p); err != nil {
			s.closeWith(err)
			return
		}
	}
	if s.measuring.Load() {
		s.speed.Add(uint64(len(data)))
	}
}

// SendSpeed 返回发送码率（字节/秒），首次查询才启动套接字流量统计。
func (s *Sender) SendSpeed() uint64 { s.measuring.Store(true); return s.speed.Speed() }

// SendTotalBytes 返回累计发送字节数。
func (s *Sender) SendTotalBytes() uint64 { s.measuring.Store(true); return s.speed.Total() }

// Close 停止发送。
func (s *Sender) Close() {
	s.closeWith(nil)
}

// closeWith 携带错误原因关闭发送器所有连接并触发清理回调。
func (s *Sender) closeWith(err error) {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.connected.Store(false)
		if s.talk != nil {
			s.talk.Release()
		}
		if s.control != nil {
			_ = s.control.Close() // 尽力清理：解除接收报告的阻塞
		}
		if s.udpConn != nil {
			_ = s.udpConn.Close() // 尽力清理：关闭套接字
		}
		if s.tcpConn != nil {
			_ = s.tcpConn.Close() // 尽力清理：关闭TCP连接
		}
		if s.passiveLn != nil {
			_ = s.passiveLn.Close() // 尽力清理：关闭监听器
		}
		fn := s.onClose
		close(s.stopCh)
		s.mu.Unlock()
		if fn != nil {
			go fn(err)
		}
	})
}

// noopRead 在需要保持 TCP 读循环时用。
func noopRead(r io.Reader) {
	buf := make([]byte, 4096)
	for {
		if _, err := r.Read(buf); err != nil {
			return
		}
	}
}
