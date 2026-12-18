package netx

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// startUDP 启动回环上的 UDP 服务，返回服务、登记表和地址；测试结束自动关闭。
func startUDP(t *testing.T, opts UDPOptions, h func(*UDPSession, []byte)) (*UDPServer, *Registry, *net.UDPAddr) {
	t.Helper()
	reg := NewRegistry()
	srv := NewUDPServer(reg, opts, h)
	pc, err := ListenUDP(context.Background(), "127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(pc); err != nil {
			t.Errorf("Serve: %v", err)
		}
	}()
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		<-done
	})
	return srv, reg, pc.LocalAddr().(*net.UDPAddr)
}

// udpClient 创建一个连到服务端的 UDP 客户端，测试结束自动关闭。
func udpClient(t *testing.T, srv *net.UDPAddr) *net.UDPConn {
	t.Helper()
	c, err := net.DialUDP("udp", nil, srv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() }) // 尽力清理：测试结束
	return c
}

// recvString 在 3 秒内读一个数据包，返回内容。
func recvString(t *testing.T, c *net.UDPConn) string {
	t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	return string(buf[:n])
}

// echoUDP 是 UDP 回显处理函数。
func echoUDP(s *UDPSession, data []byte) { _, _ = s.Send(data) } // 尽力清理：回显失败时客户端读超时会暴露

// TestUDP_SessionPerPeer 同一对端的多个包只建一个会话，不同对端各建一个；回显能送回正确的对端。
func TestUDP_SessionPerPeer(t *testing.T) {
	_, reg, addr := startUDP(t, UDPOptions{Kind: "udp-echo"}, echoUDP)
	a, b := udpClient(t, addr), udpClient(t, addr)
	for _, msg := range []string{"a1", "a2"} {
		if _, err := a.Write([]byte(msg)); err != nil {
			t.Fatal(err)
		}
		if got := recvString(t, a); got != msg {
			t.Fatalf("got %q", got)
		}
	}
	if _, err := b.Write([]byte("b1")); err != nil {
		t.Fatal(err)
	}
	if got := recvString(t, b); got != "b1" {
		t.Fatalf("got %q", got)
	}
	list := reg.List()
	if len(list) != 2 {
		t.Fatalf("会话数 %d", len(list))
	}
	ap := a.LocalAddr().(*net.UDPAddr)
	if list[0].Proto != UDP || list[0].Kind != "udp-echo" || list[0].PeerPort != ap.Port || !idPattern.MatchString(list[0].ID) {
		t.Fatalf("会话信息 %+v", list[0])
	}
}

// TestUDP_BadAddr 监听地址不合法时 ListenUDP 返回错误。
func TestUDP_BadAddr(t *testing.T) {
	if _, err := ListenUDP(context.Background(), "bad host", 1); err == nil {
		t.Fatal("非法地址应当失败")
	}
}

// TestUDP_SessionTimeout 超过会话超时没收到数据的会话被销毁并触发 OnClose；有数据的会话保持。
func TestUDP_SessionTimeout(t *testing.T) {
	var closed atomic.Int32
	_, reg, addr := startUDP(t, UDPOptions{
		SessionTimeout: 80 * time.Millisecond, ManageInterval: 10 * time.Millisecond,
		OnClose: func(*UDPSession) { closed.Add(1) },
	}, echoUDP)
	c := udpClient(t, addr)
	if _, err := c.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	recvString(t, c)
	waitFor(t, "会话超时销毁", func() bool { return reg.Len() == 0 && closed.Load() == 1 })
	// 超时销毁后同一对端再发包，会建立新会话。
	if _, err := c.Write([]byte("y")); err != nil {
		t.Fatal(err)
	}
	if got := recvString(t, c); got != "y" {
		t.Fatalf("got %q", got)
	}
}

// TestUDP_NoTimeoutWhenZero 会话超时为 0 时不销毁会话。
func TestUDP_NoTimeoutWhenZero(t *testing.T) {
	_, reg, addr := startUDP(t, UDPOptions{ManageInterval: 5 * time.Millisecond}, echoUDP)
	c := udpClient(t, addr)
	if _, err := c.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	recvString(t, c)
	time.Sleep(100 * time.Millisecond) // 反向断言：证明「没有超时」只能等一段时间看会话是否还在
	if reg.Len() != 1 {
		t.Fatalf("会话数 %d", reg.Len())
	}
}

// TestUDP_KickSession 通过登记表踢掉 UDP 会话：会话消失并触发 OnClose，重复踢返回 false。
func TestUDP_KickSession(t *testing.T) {
	var closed atomic.Int32
	_, reg, addr := startUDP(t, UDPOptions{OnClose: func(*UDPSession) { closed.Add(1) }}, echoUDP)
	c := udpClient(t, addr)
	if _, err := c.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	recvString(t, c)
	id := reg.List()[0].ID
	if !reg.Kick(id) || reg.Kick(id) {
		t.Fatal("第一次踢应成功，第二次应返回 false")
	}
	if closed.Load() != 1 || reg.Len() != 0 {
		t.Fatalf("closed=%d len=%d", closed.Load(), reg.Len())
	}
}

// TestUDP_Concurrent 许多对端同时发包，配合 -race 检查竞争；每个对端都收到自己的回显。
func TestUDP_Concurrent(t *testing.T) {
	_, reg, addr := startUDP(t, UDPOptions{}, echoUDP)
	var wg sync.WaitGroup
	for i := range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := net.DialUDP("udp", nil, addr)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			msg := []byte{byte('a' + i%26), byte(i)}
			if _, err := c.Write(msg); err != nil {
				t.Error(err)
				return
			}
			if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Error(err)
				return
			}
			buf := make([]byte, 16)
			if n, err := c.Read(buf); err != nil || string(buf[:n]) != string(msg) {
				t.Errorf("回显 %v %v", buf[:n], err)
			}
		}()
	}
	wg.Wait()
	if reg.Len() != 30 {
		t.Fatalf("会话数 %d，应为 30", reg.Len())
	}
}

// TestUDP_EmptyDatagram 长度为 0 的数据包也会建立会话并交给处理函数，不会让服务崩溃。
func TestUDP_EmptyDatagram(t *testing.T) {
	got := make(chan int, 1)
	_, reg, addr := startUDP(t, UDPOptions{}, func(_ *UDPSession, data []byte) { got <- len(data) })
	c := udpClient(t, addr)
	if _, err := c.Write(nil); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-got:
		if n != 0 {
			t.Fatalf("长度 %d", n)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("空包没有交给处理函数")
	}
	if reg.Len() != 1 {
		t.Fatalf("会话数 %d", reg.Len())
	}
}

// TestUDP_LargeDatagram 接近上限的大包完整送达，没有被截断。
func TestUDP_LargeDatagram(t *testing.T) {
	got := make(chan int, 1)
	_, _, addr := startUDP(t, UDPOptions{}, func(_ *UDPSession, data []byte) { got <- len(data) })
	c := udpClient(t, addr)
	const size = 9000 // 回环上大于常见 MTU 又不会被系统拒绝的大小
	if _, err := c.Write(make([]byte, size)); err != nil {
		t.Skipf("系统不允许发送 %d 字节的 UDP 包：%v", size, err)
	}
	select {
	case n := <-got:
		if n != size {
			t.Fatalf("长度 %d，应为 %d", n, size)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("大包没有送达")
	}
}

// TestUDP_CloseDropsAll 关闭服务会销毁所有会话并触发 OnClose；重复关闭安全；关闭后再 Serve 返回 ErrClosed。
func TestUDP_CloseDropsAll(t *testing.T) {
	var closed atomic.Int32
	srv, reg, addr := startUDP(t, UDPOptions{OnClose: func(*UDPSession) { closed.Add(1) }}, echoUDP)
	c := udpClient(t, addr)
	if _, err := c.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	recvString(t, c)
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("重复关闭应成功：%v", err)
	}
	if reg.Len() != 0 || closed.Load() != 1 {
		t.Fatalf("len=%d closed=%d", reg.Len(), closed.Load())
	}
	pc, err := ListenUDP(context.Background(), "127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if err := srv.Serve(pc); err == nil {
		t.Fatal("关闭后 Serve 应返回错误")
	}
}
