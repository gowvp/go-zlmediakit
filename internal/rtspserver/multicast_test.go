package rtspserver

import (
	"bytes"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"golang.org/x/net/ipv4"
)

// TestMulticastRange 地址池应绕过使用中的地址，耗尽或区间无效时不允许发送到其他地址。
func TestMulticastRange(t *testing.T) {
	m := NewMulticast(config.New())
	lo, hi := "239.2.3.1", "239.2.3.2"
	for _, bad := range []string{"", "127.0.0.1", "ff02::1", "239.2.3.3"} {
		if m.allocate(bad, hi).IsValid() {
			t.Fatal(bad)
		}
	}
	a, b := netip.MustParseAddr(lo), netip.MustParseAddr(hi)
	if m.allocate(lo, hi) != a {
		t.Fatal("首个地址不符")
	}
	m.used[a] = true
	if m.allocate(lo, hi) != b {
		t.Fatal("第二个地址不符")
	}
	m.used[b] = true
	if m.allocate(lo, hi).IsValid() {
		t.Fatal("不应重复分配")
	}
	delete(m.used, a)
	if m.allocate(lo, hi) != a {
		t.Fatal("释放后无法重新分配")
	}
}

// 允许超长：在同一个推流生命周期里验证共享控制会话、内核组播接口和收到的完整 RTP。
// TestMulticastSharedStream 通过回环上的 RTSP 发布者和两个控制连接，检查同流只用一套真实 UDP 套接字。
func TestMulticastSharedStream(t *testing.T) {
	m := NewMulticast(config.New())
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	addr, reg := startServer(t, m)
	raw := "rtsp://" + addr + "/live/group"
	pub, err := rtspwire.NewPublisher(addr, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = pub.Close() // 尽力清理：结束回环推流
	}()
	if !pub.Announce(testSDP) || pub.SetupAll(testSDP) != 1 || !pub.Record() {
		t.Fatal(pub.Steps)
	}
	if reg.Find("rtsp", "", "live", "group") == nil {
		t.Fatal("推流未登记")
	}
	a := joinGroup(t, addr, raw)
	b := joinGroup(t, addr, raw)
	if a != b {
		t.Fatalf("同流分配了两组地址 %q %q", a, b)
	}
	receiver := loopReceiver(t, m)
	data := []byte{0x80, 0xe0, 0, 1, 0, 0, 0, 7, 1, 2, 3, 4, 0x65, 1, 2}
	if err := pub.SendInterleaved(0, data); err != nil {
		t.Fatal(err)
	}
	if err := receiver.SetReadDeadline(time.Now().Add(testWait)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1024)
	n, peer, err := receiver.ReadFromUDP(buf)
	if err != nil || !peer.IP.IsLoopback() || !bytes.Equal(buf[:n], data) {
		t.Fatalf("组播收包 %v %x %v", peer, buf[:n], err)
	}
	t.Logf("回环 UDP %v 收到 %d 字节 RTP，内容逐字节一致", peer, n)
}

// joinGroup 保持连接直到测试结束，便于验证两个用户共享同一个组播地址和端口。
func joinGroup(t *testing.T, addr, raw string) string {
	t.Helper()
	c, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close() // 尽力清理：测试结束后释放组播观看者
	})
	var value string
	for i, method := range []string{"DESCRIBE", "SETUP"} {
		var h [][2]string
		if i == 1 {
			raw += "/trackID=0"
			h = append(h, [2]string{"Transport", "RTP/AVP;multicast"})
		}
		if err := c.Write(rtspwire.Request(method, raw, i+1, h, "")); err != nil {
			t.Fatal(err)
		}
		r, err := c.ReadResponse(testWait)
		if err != nil || r.Status != 200 {
			t.Fatalf("组播协商 %v %+v", err, r)
		}
		if v, ok := r.Header("Transport"); ok {
			value = v
		}
	}
	if !strings.Contains(value, ";source=127.0.0.1;") || !strings.Contains(value, ";ttl=64;") {
		t.Fatal(value)
	}
	return value
}

// loopReceiver 仅为回环测试启用内核组播回送。生产发送端和官方一样关闭回送。
func loopReceiver(t *testing.T, m *Multicast) *net.UDPConn {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.groups) != 1 {
		t.Fatalf("组播组数 %d", len(m.groups))
	}
	for _, g := range m.groups {
		if len(g.members) != 2 {
			t.Fatal("共享人数不符")
		}
		tr := g.sender.tracks[0]
		pc := ipv4.NewPacketConn(tr.udp)
		iface, err := pc.MulticastInterface()
		if err != nil || iface == nil || iface.Flags&net.FlagLoopback == 0 {
			t.Fatalf("发送接口不是回环 %v %v", iface, err)
		}
		if err := pc.SetMulticastLoopback(true); err != nil {
			t.Fatal(err)
		}
		c, err := net.ListenUDP("udp4", tr.peer)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = c.Close() // 尽力清理：离开本地测试组
		})
		if err := ipv4.NewPacketConn(c).JoinGroup(iface, tr.peer); err != nil {
			t.Fatal(err)
		}
		return c
	}
	t.Fatal("未建立组播通道")
	return nil
}
