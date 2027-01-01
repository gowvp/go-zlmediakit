package rtspserver

import (
	"slices"
	"sync"
	"time"

	"github.com/pion/rtcp"

	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/version"
)

// reportInterval 与官方每轨的报告间隔一致，播放端首包前额外发送一次 SR。
const reportInterval = 5 * time.Second

// reports 按会话和轨道隔离统计。UDP 的两个读协程和播放写协程通过同一把锁更新。
type reports struct {
	mu   sync.Mutex
	send *rtp.SendContext
	recv *rtp.RecvContext
	last time.Time
	ssrc uint32
}

// feedback 只接受当前轨道的报告，避免把别的源的时钟或往返时延记到这条轨道。
func (tr *transport) feedback(data []byte) bool {
	packets := rtp.ParseRTCP(data)
	r := &tr.reports
	r.mu.Lock()
	defer r.mu.Unlock()
	valid := false
	// 复合包按线性顺序处理，每个报告块最多包含 31 个源。
	for _, p := range packets {
		if p.Version != 2 {
			continue
		}
		if p.PT == rtp.RTCPTypeSR && r.recv != nil && (r.ssrc == 0 || p.SSRC == r.ssrc) {
			r.recv.OnRTCP(p)
			tr.rec.input.SetNtpStamp(p.RTPStamp, p.NtpUnixMS())
			valid = true
		}
		if p.PT == rtp.RTCPTypeRR && r.send != nil {
			// 零报告块的 RR 仍是合法心跳，含报告块时只采纳当前轨道。
			empty := len(p.Items) == 0
			p.Items = slices.DeleteFunc(p.Items, func(item rtp.ReportItem) bool { return item.SSRC != r.ssrc })
			if empty || len(p.Items) > 0 {
				r.send.OnRTCP(p)
				valid = true
			}
		}
	}
	return valid
}

// update 只将校验通过的 RTP 计入统计。官方字节数含 RTP 头，不含 TCP 交织前缀。
func (r *reports) update(p *rtp.Packet) []byte {
	r.ssrc = p.SSRC()
	if r.recv != nil {
		r.recv.OnRTP(p.Seq(), p.Stamp(), p.NtpStamp, p.SampleRate, len(p.RTP()))
	} else {
		r.send.OnRTP(p.Stamp(), p.NtpStamp, len(p.RTP()))
	}
	if p.NtpStamp == 0 && p.Stamp() == 0 || time.Since(r.last) <= reportInterval {
		return nil
	}
	r.last = time.Now()
	if r.recv != nil {
		return r.recv.CreateRR(r.ssrc+1, r.ssrc)
	}
	return r.send.CreateSR(r.ssrc)
}

// sendReport 分开发送报告和 CNAME，避免把官方的两个网络包合成一个。
func (s *session) sendReport(tr *transport, data []byte, ssrc uint32) error {
	return s.queueReport(tr, data, ssrc, s.write)
}

// queueReport 和 sendReport 做同样的事，只是 TCP 交织帧交给 emit 处理，让合并写的一批媒体包能把报告放在同一次写入里；
// UDP 的报告仍然直接发往对端的 RTCP 端口。
func (s *session) queueReport(tr *transport, data []byte, ssrc uint32, emit func([]byte) error) error {
	if len(data) == 0 {
		return nil
	}
	desc, err := rtcp.NewCNAMESourceDescription(ssrc, version.ServerName()).Marshal()
	if err != nil {
		return err
	}
	for _, b := range [][]byte{data, desc} {
		if tr.udp != nil {
			n, err := tr.rtcp.WriteToUDP(b, tr.rtcpPeer)
			s.total.Add(uint64(n))
			s.trafficOut(n)
			if err != nil {
				return err
			}
			continue
		}
		frame := append([]byte{'$', tr.channel + 1, byte(len(b) >> 8), byte(len(b))}, b...)
		if err := emit(frame); err != nil {
			return err
		}
	}
	return nil
}

// readRTCP 在 PAUSE 期间继续收报告和保活，会话关闭时由端口关闭唤醒。
func (s *session) readRTCP(tr *transport) {
	defer s.Close()
	buf := make([]byte, readSize)
	idle := s.srv.TCPOptions().IdleTimeout
	if !s.publisher {
		idle *= udpKeepAliveFactor
	}
	for {
		n, peer, err := tr.rtcp.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if !peer.IP.Equal(tr.rtcpPeer.IP) || peer.Port != tr.rtcpPeer.Port || !tr.feedback(buf[:n]) {
			continue
		}
		s.total.Add(uint64(n))
		s.trafficIn(n)
		if err := s.conn.SetReadDeadline(time.Now().Add(idle)); err != nil {
			return
		}
	}
}
