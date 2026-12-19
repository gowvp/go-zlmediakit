package rtpsender

import (
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestReportCounters 用真实相邻端口接收报告，校验 SR 包数、字节数和接收报告续期。
// 允许超长：同一次收发必须共享两个套接字、累计计数和连接的关闭结果。
func TestReportCounters(t *testing.T) {
	dst, err := allocSockPair(t.Context(), newPortPool("35000-39000"), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer dst.release()
	args := Args{ConType: ConUDPActive, SSRC: "81", DstURL: "127.0.0.1", DstPort: dst.localRTPPort(), ListenIP: "127.0.0.1", UDPRtcpTimeout: true}
	s := NewSender(args, "")
	t.Cleanup(s.Close)
	if _, err := s.start(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	m, err := rtp.NewMaker(rtp.MakerConfig{MTU: 1400, SSRC: 81, SampleRate: 8000})
	if err != nil {
		t.Fatal(err)
	}
	p := m.Make(media.TrackAudio, []byte{1, 2, 3}, true, 20)
	s.reports.mu.Lock()
	s.reports.lastSend = time.Now().Add(-time.Minute)
	s.reports.mu.Unlock()
	s.sendPacket(p)
	if err := dst.rtcp.SetReadDeadline(time.Now().Add(controllerTimeout)); err != nil {
		t.Fatal(err)
	}
	var buf [1500]byte
	n, peer, err := dst.rtcp.ReadFrom(buf[:])
	if err != nil {
		t.Fatal(err)
	}
	sr := rtp.ParseRTCP(buf[:n])
	if len(sr) != 1 || sr[0].SSRC != 82 || sr[0].PacketCount != 1 || sr[0].OctetCount != uint32(len(p.Data)) || sr[0].RTPStamp != p.Stamp() {
		t.Fatalf("报告字段异常 %x", buf[:n])
	}
	waitReport(t, s.reports, dst.rtcp, peer)
	s.reports.mu.Lock()
	s.reports.lastRecv = time.Now().Add(-time.Minute)
	s.reports.mu.Unlock()
	if err := s.reports.sent(p); !errors.Is(err, errWaitRR) {
		t.Fatalf("未按预期超时 %v", err)
	}
}

// waitReport 通过真实反馈包触发续期，在读锁保护下检测接收时间，避免调度先后影响断言。
func waitReport(t *testing.T, r *reports, conn net.PacketConn, peer net.Addr) {
	t.Helper()
	now := time.Now()
	if _, err := conn.WriteTo(rtp.NewRecvContext(nil).CreateRR(88, 81), peer); err != nil {
		t.Fatal(err)
	}
	until := time.After(controllerTimeout)
	for {
		r.mu.Lock()
		updated := !r.lastRecv.Before(now)
		r.mu.Unlock()
		if updated {
			return
		}
		select {
		case <-until:
			t.Fatal("报告没有续期")
		case <-time.After(time.Millisecond):
		}
	}
}

// TestRandomPortPairsExclusive 两个独立发送器若随机选到相同端口，必须让后启动的一路重选，避免 RR 续期串到另一条流上。
func TestRandomPortPairsExclusive(t *testing.T) {
	first, err := allocSockPair(t.Context(), newPortPool("39000-43000"), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer first.release()
	narrow := &portPool{free: []uint16{first.pos}}
	second, err := tryPair(t.Context(), narrow, "127.0.0.1")
	if err == nil {
		defer second.release()
		t.Fatalf("两路独立发送器同时绑定了 %d 和 %d，反馈会误投", first.localRTPPort(), first.localRTPPort()+1)
	}
}

// TestSenderPortPoolRecycle 两路独立 SSRC 在同一个端口对上竞争，首路退出后第二路才能重新绑定。
func TestSenderPortPoolRecycle(t *testing.T) {
	dst, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	args := Args{SSRC: "101", ListenIP: "127.0.0.1", ConType: ConUDPActive, DstURL: "127.0.0.1", DstPort: uint16(dst.LocalAddr().(*net.UDPAddr).Port), UDPRtcpTimeout: true}
	a := NewSender(args, "")
	t.Cleanup(a.Close)
	port, err := a.start(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	args.SSRC = "102"
	pool := fmt.Sprintf("%d-%d", port, port+2)
	b := NewSender(args, pool)
	t.Cleanup(b.Close)
	if _, err := b.start(t.Context(), nil); err == nil {
		t.Fatal("端口已耗尽但仍然启动成功")
	}
	a.Close()
	c := NewSender(args, pool)
	t.Cleanup(c.Close)
	if p, err := c.start(t.Context(), nil); err != nil || p != port {
		t.Fatalf("启动端口 %d，预期 %d，错误 %v", p, port, err)
	}
}
