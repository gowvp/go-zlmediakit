package rtpsender

import (
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

const (
	// 官方 HTTP 接口只接收 udp_rtcp_timeout 开关，两个间隔由发送器固定，单位是毫秒。
	defaultRtcpTimeoutMs = 30000
	defaultRtcpSendMs    = 5000
	// rtcpBufferSize 足以接收一整个 UDP 数据报，防止复合报告在中途截断。
	rtcpBufferSize = 65536
)

// errWaitRR 使用官方的接收报告超时文字，方便 Hook 接收方区分打洞超时。
var errWaitRR = errors.New("recv rr rtcp timeout")

// reports 把同一条 UDP 外发的统计和反馈地址放在一起，读协程与发包协程共用一把锁。
type reports struct {
	mu                 sync.Mutex
	socket             net.PacketConn
	peer               net.Addr
	stats              *rtp.SendContext
	lastSend, lastRecv time.Time
	interval, timeout  time.Duration
}

// startReports 在 RTP 接通后才启用 RTCP。指定源端口时若相邻端口被占用，官方仍然继续发送媒体。
func (s *Sender) startReports() {
	addr := *s.udpPeer.(*net.UDPAddr)
	addr.Port++
	if s.control == nil {
		conn, err := netx.ListenUDP(context.Background(), bindHost(s.args.ListenIP), s.localPort()+1)
		if err != nil {
			slog.Warn("绑定 RTCP 端口失败", "error", err)
			return
		}
		s.control = conn
	}
	now := time.Now()
	s.reports = &reports{
		socket: s.control, peer: &addr, stats: rtp.NewSendContext(nil),
		lastSend: now, lastRecv: now,
		interval: time.Duration(s.args.RtcpSendMs) * time.Millisecond,
		timeout:  time.Duration(s.args.RtcpTimeoutMs) * time.Millisecond,
	}
	go s.reports.receive()
}

// receive 以第一份反馈的来源作为打洞后的地址，只有解析出的有效报告才能续期。
func (r *reports) receive() {
	buf := make([]byte, rtcpBufferSize)
	bound := false
	for {
		n, addr, err := r.socket.ReadFrom(buf)
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				slog.Debug("接收 RTCP 报告失败", "error", err)
			}
			return
		}
		packets := rtp.ParseRTCP(buf[:n])
		r.mu.Lock()
		if !bound {
			r.peer, bound = addr, true
		}
		for _, packet := range packets {
			r.stats.OnRTCP(packet)
			r.lastRecv = time.Now()
		}
		r.mu.Unlock()
	}
}

// sent 按实际发送的 RTP 计数，只在送出媒体时检查超时。写套接字放在锁外以免阻塞接收。
func (r *reports) sent(p *rtp.Packet) error {
	now := time.Now()
	var sr []byte
	r.mu.Lock()
	r.stats.OnRTP(p.Stamp(), p.NtpStamp, len(p.Data))
	if now.Sub(r.lastSend) > r.interval {
		r.lastSend = now
		sr = r.stats.CreateSR(binary.BigEndian.Uint32(p.RTP()[8:]) + 1)
	}
	peer, expired := r.peer, now.Sub(r.lastRecv) > r.timeout
	r.mu.Unlock()
	if sr != nil {
		if _, err := r.socket.WriteTo(sr, peer); err != nil {
			slog.Debug("发送 RTCP 报告失败", "error", err)
		}
	}
	if expired {
		return errWaitRR
	}
	return nil
}
