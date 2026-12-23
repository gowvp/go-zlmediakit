package rtspserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// transport 保存单条媒体轨道的 TCP 通道或 UDP 地址，避免混用不同轨道。
type transport struct {
	desc           *rtsp.SDPTrack
	url            string
	ready          bool
	channel        byte
	udp, rtcp      *net.UDPConn
	peer, rtcpPeer *net.UDPAddr
	reports        reports
	rec            *receiver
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
		multi := strings.Contains(raw, "multicast")
		if mode == 0 && !tcp || mode == 1 && (tcp || multi) || mode == 2 && !multi || multi && tcp || s.group != nil && !multi {
			return s.reply(r, "461 Unsupported transport", nil, "")
		}
		if multi {
			return s.setupGroup(r, tr)
		}
		ssrc := s.stream.ssrc[tr.desc.Type]
		if p := s.stream.latest[tr.desc.Type].Load(); p != nil {
			ssrc = p.SSRC()
		}
		tr.ready = true
		if tcp {
			return s.setupTCP(r, tr, raw, ssrc)
		}
		return s.setupUDP(r, tr, raw, ssrc)
	}
	return errors.New("未找到 RTSP 轨道")
}

// setupUDP 单播为每个观看者单独绑定 RTP 和 RTCP，组播由地址池共享端口。
func (s *session) setupUDP(r *rtsp.Request, tr *transport, raw string, ssrc uint32) error {
	a, b, valid := pair(raw, "client_port")
	if !valid || a == 0 || b == 0 {
		return s.reject(r, "461 Unsupported Transport", "")
	}
	tr.peer = &net.UDPAddr{IP: s.conn.RemoteAddr().(*net.TCPAddr).IP, Port: a}
	udp, rtcp, port, err := rtsp.BindUDPPair(s.conn.LocalAddr().(*net.TCPAddr).IP)
	tr.udp, tr.rtcp = udp, rtcp
	if err != nil {
		return s.reject(r, "461 Unsupported Transport", "")
	}
	tr.rtcpPeer = &net.UDPAddr{IP: tr.peer.IP, Port: b}
	s.reportReaders.Go(func() { s.readRTCP(tr) })
	text := fmt.Sprintf("RTP/AVP/UDP;unicast;client_port=%d-%d;server_port=%d-%d;ssrc=%08X", a, b, port, port+1, ssrc)
	return s.ok(r, headers{{"Transport", text}})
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
// 官方组播从 SETUP 开始发送，PLAY 没有新的读者触发回复，见 TestMulticastSetup。
func (s *session) play(r *rtsp.Request) error {
	if s.publisher {
		return s.reject(r, "404 Stream Not Found", "")
	}
	if s.group != nil {
		return nil
	}
	if s.vod != nil {
		return s.playVOD(r)
	}
	urls := s.playRTPInfo()
	if len(urls) == 0 {
		return errors.New("RTSP 尚未 SETUP")
	}
	if s.stopPlay != nil {
		go func() {
			if s.waitNextPacket() {
				_ = s.ok(r, headers{{"Range", "npt=0.00-"}, {"RTP-Info", strings.Join(urls, ",")}}) // 尽力清理：会话断开时忽略
			}
		}()
		return nil
	}
	if err := s.ok(r, headers{{"Range", "npt=0.00-"}, {"RTP-Info", strings.Join(urls, ",")}}); err != nil {
		return err
	}
	s.setSocketFlags()
	s.startSend()
	return nil
}

// waitNextPacket 在直播流重复 PLAY 时等待下一个数据包到达再回应，对齐官方 _on_send_rtp 触发时机。
func (s *session) waitNextPacket() bool {
	if s.stream == nil {
		return false
	}
	if s.stream.packets != nil {
		sub := s.stream.packets.Subscribe(ring.SubOptions{NoCache: true})
		defer sub.Close()
		select {
		case <-s.ctx.Done():
			return false
		case _, ok := <-sub.C():
			return ok
		}
	}
	if mux, err := media.MuxerFromSource(s.source); err == nil && mux != nil {
		sub := mux.Subscribe(ring.SubOptions{NoCache: true})
		defer sub.Close()
		select {
		case <-s.ctx.Done():
			return false
		case _, ok := <-sub.C():
			return ok
		}
	}
	return false
}

// startSend 启动单播发送协程并登记观看者；发送自行结束时关闭会话，被主动取消则不关。
// 观看者在会话结束时才注销，暂停后再恢复不会重复登记。
func (s *session) startSend() {
	ctx, cancel := context.WithCancel(context.Background())
	s.stopPlay = cancel
	s.joinViewers()
	s.workers.Go(func() {
		s.sendLoop(ctx)
		if ctx.Err() == nil {
			s.Close()
		}
	})
}

// joinViewers 把本会话登记为所播放输出（rtsp）的观看者，已登记过就不再重复。
// 官方版在第一次 PLAY 开始发送时才挂到输出上，PAUSE 后观看者仍保留，直到会话结束，所以点播和直播都这样处理。
func (s *session) joinViewers() {
	if s.viewer == nil {
		s.viewer = s.source.AttachPlayer(media.Player{Sock: *s.Sock(), TypeID: s.srv.TCPOptions().Kind})
	}
}

// playRTPInfo 按已 SETUP 的轨道列出 PLAY 响应里的 RTP-Info 项，序号和时间戳取该轨道最近发出的包。
func (s *session) playRTPInfo() []string {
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
	return urls
}

// sendLoop 单播每会话、组播每路流独立消费有界队列，暂停或断流时移除读者。
// 环里同一批写入的包会合并成一次发送，对应官方版合并写刷出后的一次批量发送。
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
			if !ok {
				return
			}
			batch, more := collectBatch(item, sub.C())
			if s.sendBatch(batch) != nil || !more {
				return
			}
		}
	}
}

// collectBatch 从队列里取齐和 first 同一批写入的包。同一批数据在环的锁内一起入队，所以后续的包马上就在；
// 队列中途被关闭时返回已取到的部分，并用第二个返回值告知队列已经结束。
func collectBatch(first ring.Item[*rtp.Packet], ch <-chan ring.Item[*rtp.Packet]) ([]*rtp.Packet, bool) {
	batch := []*rtp.Packet{first.Data}
	for item := first; item.More; {
		var ok bool
		if item, ok = <-ch; !ok {
			return batch, false
		}
		batch = append(batch, item.Data)
	}
	return batch, true
}

// trackOf 找到承载这个包的已协商轨道，没有就返回 nil。
func (s *session) trackOf(p *rtp.Packet) *transport {
	for _, tr := range s.tracks {
		if tr.desc.Type == p.Type && tr.ready {
			return tr
		}
	}
	return nil
}

// sendBatch 按已协商的传输发送一批包：TCP 的交织帧（含发送报告）合并成一次写入，UDP 逐包发出且不带交织前缀。
func (s *session) sendBatch(pkts []*rtp.Packet) error {
	var buf []byte
	emit := func(b []byte) error { buf = append(buf, b...); return nil }
	for _, p := range pkts {
		tr := s.trackOf(p)
		if tr == nil {
			continue
		}
		// 组播的共享发送端没有单播报告上下文。
		if tr.reports.send != nil {
			tr.reports.mu.Lock()
			report := tr.reports.update(p)
			tr.reports.mu.Unlock()
			if err := s.queueReport(tr, report, p.SSRC(), emit); err != nil {
				return err
			}
		}
		if tr.udp == nil {
			buf = append(buf, p.Data...)
			continue
		}
		n, err := tr.udp.WriteToUDP(p.RTP(), tr.peer)
		s.total.Add(uint64(n))
		if err != nil {
			return err
		}
	}
	if len(buf) == 0 {
		return nil
	}
	return s.write(buf)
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
