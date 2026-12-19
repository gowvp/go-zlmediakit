package rtspserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// pairAttempts 限制端口繁忙时的重试次数。
const pairAttempts = 32

// transport 保存单条媒体轨道的 TCP 通道或 UDP 地址，避免混用不同轨道。
type transport struct {
	desc      *rtsp.SDPTrack
	url       string
	ready     bool
	channel   byte
	udp, rtcp *net.UDPConn
	peer      *net.UDPAddr
	rec       *receiver
}

// setup 按 control URL 找到对应的轨道，只有单轨时才允许省略 control。
func (s *session) setup(r *rtsp.Request) error {
	if s.stopPlay != nil {
		return s.reject(r, "454 Session Not Found", "")
	}
	for _, tr := range s.tracks {
		if len(s.tracks) != 1 && !strings.HasPrefix(fullURL(r), tr.url) {
			continue
		}
		if tr.ready {
			return errors.New("RTSP 轨道重复 SETUP")
		}
		raw := r.Header("Transport")
		tcp := strings.Contains(raw, "TCP")
		mode := s.srv.cfg.Transport
		if mode == 0 && !tcp || mode == 1 && tcp || strings.Contains(raw, "multicast") || mode == 2 {
			return s.reply(r, "461 Unsupported transport", nil, "")
		}
		ssrc := s.stream.ssrc[tr.desc.Type]
		if p := s.stream.latest[tr.desc.Type].Load(); p != nil {
			ssrc = p.SSRC()
		}
		tr.ready = true
		if tcp {
			return s.setupTCP(r, tr, raw, ssrc)
		}
		a, b, valid := pair(raw, "client_port")
		if !valid || a == 0 || b == 0 {
			return s.reject(r, "461 Unsupported Transport", "")
		}
		tr.peer = &net.UDPAddr{IP: s.conn.RemoteAddr().(*net.TCPAddr).IP, Port: a}
		port, err := tr.bind(s.conn.LocalAddr().(*net.TCPAddr).IP)
		if err != nil {
			return s.reject(r, "461 Unsupported Transport", "")
		}
		text := fmt.Sprintf("RTP/AVP/UDP;unicast;client_port=%d-%d;server_port=%d-%d;ssrc=%08X", a, b, port, port+1, ssrc)
		return s.ok(r, headers{{"Transport", text}})
	}
	return errors.New("未找到 RTSP 轨道")
}

// pair 读取两个无符号端口或通道，拒绝负值、溢出和缺失字段。
func pair(raw, key string) (int, int, bool) {
	for item := range strings.SplitSeq(raw, ";") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(item), key+"="); ok {
			a, b, found := strings.Cut(v, "-")
			x, err := strconv.ParseUint(a, 10, 16)
			y, err2 := strconv.ParseUint(b, 10, 16)
			return int(x), int(y), found && err == nil && err2 == nil
		}
	}
	return 0, 0, false
}

// bind 分配相邻的 RTP 和 RTCP 端口，偶数给 RTP，冲突时回收后再试。
func (tr *transport) bind(ip net.IP) (int, error) {
	for range pairAttempts {
		first, err := net.ListenUDP("udp", &net.UDPAddr{IP: ip})
		if err != nil {
			return 0, err
		}
		port := first.LocalAddr().(*net.UDPAddr).Port
		second, err := net.ListenUDP("udp", &net.UDPAddr{IP: ip, Port: port ^ 1})
		if err != nil {
			_ = first.Close() // 尽力清理：第二个端口已被占用
			continue
		}
		tr.udp, tr.rtcp = first, second
		if port%2 != 0 {
			tr.udp, tr.rtcp = second, first
		}
		return port &^ 1, nil
	}
	return 0, errors.New("没有可用的 UDP 端口对")
}

// close 关闭端口对，同时唤醒可能阻塞的 UDP 接收协程。
func (tr *transport) close() {
	if tr.udp != nil {
		_ = tr.udp.Close()  // 尽力清理：会话已结束
		_ = tr.rtcp.Close() // 尽力清理：成对关闭 RTCP 端口
	}
}

// readUDP 只接收控制连接对端的包，持续有媒体时同步刷新推流超时。
func (s *session) readUDP(tr *transport) {
	defer s.Close()
	buf := make([]byte, readSize)
	for {
		n, peer, err := tr.udp.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if !peer.IP.Equal(tr.peer.IP) {
			continue
		}
		s.total.Add(uint64(n))
		if err := s.receive(tr, buf[:n]); err != nil {
			return
		}
		if err := s.conn.SetReadDeadline(time.Now().Add(s.srv.TCPOptions().IdleTimeout)); err != nil {
			return
		}
	}
}

// play 先发送带实时序号的控制响应，再开始写媒体，确保客户端先收到 PLAY。
func (s *session) play(r *rtsp.Request) error {
	if s.publisher {
		return s.reject(r, "404 Stream Not Found", "")
	}
	var urls []string
	for _, tr := range s.tracks {
		if !tr.ready {
			continue
		}
		var seq uint16
		var stamp uint32
		if p := s.stream.latest[tr.desc.Type].Load(); p != nil {
			seq, stamp = p.Seq(), p.Stamp()
		}
		urls = append(urls, fmt.Sprintf("url=%s;seq=%d;rtptime=%d", tr.url, seq, stamp))
	}
	if len(urls) == 0 {
		return errors.New("RTSP 尚未 SETUP")
	}
	if err := s.ok(r, headers{{"Range", "npt=0.00-"}, {"RTP-Info", strings.Join(urls, ",")}}); err != nil {
		return err
	}
	if s.stopPlay == nil {
		ctx, cancel := context.WithCancel(context.Background())
		s.stopPlay = cancel
		s.workers.Go(func() { s.sendLoop(ctx) })
	}
	return nil
}

// sendLoop 每个播放者独立消费有界队列，暂停或断流时移除读者。
func (s *session) sendLoop(ctx context.Context) {
	s.source.AddReader()
	defer s.source.RemoveReader()
	if s.stream.packets == nil {
		s.sendFrames(ctx)
		return
	}
	sub := s.stream.packets.Subscribe(ring.SubOptions{})
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case item, ok := <-sub.C():
			if !ok || s.send(item.Data) != nil {
				s.Close()
				return
			}
		}
	}
}

// send 按已协商的传输发送，UDP 不带 TCP 交织前缀。
func (s *session) send(p *rtp.Packet) error {
	for _, tr := range s.tracks {
		if tr.desc.Type != p.Type || !tr.ready {
			continue
		}
		if tr.udp == nil {
			return s.write(p.Data)
		}
		n, err := tr.udp.WriteToUDP(p.RTP(), tr.peer)
		s.total.Add(uint64(n))
		return err
	}
	return nil
}

// setupTCP 推流按客户端通道接收，播放按轨道类型分配通道，保证原始包能直接共享。
func (s *session) setupTCP(r *rtsp.Request, tr *transport, raw string, ssrc uint32) error {
	tr.channel = byte(2 * tr.desc.Type)
	if s.publisher {
		a, _, ok := pair(raw, "interleaved")
		if !ok || a > 254 {
			return errors.New("RTSP 交织通道非法")
		}
		tr.channel = byte(a)
	}
	s.splitter.EnableInterleaved(true)
	text := fmt.Sprintf("RTP/AVP/TCP;unicast;interleaved=%d-%d;ssrc=%08X", tr.channel, tr.channel+1, ssrc)
	return s.ok(r, headers{{"Transport", text}, {"x-Transport-Options", "late-tolerance=1.400000"}, {"x-Dynamic-Rate", "1"}})
}
