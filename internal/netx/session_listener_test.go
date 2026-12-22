package netx

import (
	"crypto/tls"
	"io"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/stat"
)

// listenSessions 在本机随机端口监听，包上对象计数和会话登记，返回监听器和登记表（统计表是 reg.Stats）。
func listenSessions(t *testing.T, kind string) (net.Listener, *Registry) {
	t.Helper()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stats := stat.NewRegistry()
	reg := NewRegistry()
	reg.Stats = stats
	ln := SessionListener(TrackListener(raw, nil, stats), reg, kind)
	t.Cleanup(func() { _ = ln.Close() }) // 尽力清理：用例结束时释放监听
	return ln, reg
}

// acceptOne 在后台接受一条连接；失败时返回 nil 连接。
func acceptOne(ln net.Listener) <-chan net.Conn {
	out := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			out <- nil
			return
		}
		out <- c
	}()
	return out
}

// TestSessionListener_registerAndRemove 覆盖：接受的连接进会话表（类型、两端地址、id 与连接一致），关闭后注销，重复关闭不出错。
func TestSessionListener_registerAndRemove(t *testing.T) {
	ln, reg := listenSessions(t, "mediakit::HttpSession")
	accepted := acceptOne(ln)
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close() //nolint:errcheck // 尽力清理：测试客户端
	conn := <-accepted
	id := ConnSessionID(conn)
	info, ok := reg.Get(id)
	if !ok || info.Kind != "mediakit::HttpSession" || info.Proto != TCP {
		t.Fatalf("会话未登记：%q %+v", id, info)
	}
	if want := client.LocalAddr().(*net.TCPAddr).Port; info.PeerPort != want || info.LocalPort != ln.Addr().(*net.TCPAddr).Port {
		t.Fatalf("端口不对：%+v 客户端端口 %d", info, want)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get(id); ok || reg.Len() != 0 {
		t.Fatal("关闭后会话还在表里")
	}
	_ = conn.Close() // 尽力清理：重复关闭只验证不 panic、不影响登记表
}

// TestSessionListener_noDoubleCount 覆盖：登记会话不重复计入 TcpSession 和 Socket，计数只来自 TrackListener 一处。
func TestSessionListener_noDoubleCount(t *testing.T) {
	ln, reg := listenSessions(t, "k")
	stats := reg.Stats
	before := stats.Snapshot()
	accepted := acceptOne(ln)
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close() //nolint:errcheck // 尽力清理：测试客户端
	conn := <-accepted
	after := stats.Snapshot()
	for _, name := range []string{"TcpSession", "Socket"} {
		if after[name]-before[name] != 1 {
			t.Fatalf("%s 增加了 %d，应为 1", name, after[name]-before[name])
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if got := stats.Snapshot(); got["TcpSession"] != before["TcpSession"] || got["Socket"] != before["Socket"] {
		t.Fatalf("关闭后计数没有回到原值：%v", got)
	}
}

// TestSessionListener_kick 覆盖：按会话 id 踢人会关闭连接，客户端读到 EOF，重复踢返回 false。
func TestSessionListener_kick(t *testing.T) {
	ln, reg := listenSessions(t, "k")
	accepted := acceptOne(ln)
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close() //nolint:errcheck // 尽力清理：测试客户端
	conn := <-accepted
	id := ConnSessionID(conn)
	if !reg.Kick(id) || reg.Kick(id) {
		t.Fatal("第一次踢应成功，第二次应返回 false")
	}
	if err := client.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("被踢后客户端应读到 EOF，实际 %v", err)
	}
}

// TestConnSessionID_tlsAndPlain 覆盖：TLS 层下面的登记连接能取到 id；没登记过的连接返回空串。
func TestConnSessionID_tlsAndPlain(t *testing.T) {
	if ConnSessionID(&net.TCPConn{}) != "" {
		t.Fatal("未登记的连接应返回空串")
	}
	server, client := net.Pipe()
	defer client.Close() //nolint:errcheck // 尽力清理：内存管道
	reg := NewRegistry()
	reg.Stats = stat.NewRegistry()
	id, remove := reg.Attach(SessionInfo{Kind: "k", Proto: TCP}, -1, func() {})
	wrapped := &sessionConn{Conn: server, id: id, remove: remove}
	if got := ConnSessionID(tls.Server(wrapped, &tls.Config{})); got != id {
		t.Fatalf("TLS 包装下取到 %q，应为 %q", got, id)
	}
}
