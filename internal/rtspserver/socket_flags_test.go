package rtspserver

import (
	"crypto/tls"
	"net"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// tcpPair 建立一对回环 TCP 连接，返回客户端和服务端两端，测试结束自动关闭。
func tcpPair(t *testing.T) (client, server *net.TCPConn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() }) // 尽力清理：测试结束回收监听
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	s, err := ln.Accept()
	if err != nil {
		_ = c.Close() // 尽力清理：服务端未能接受连接
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(); _ = s.Close() }) // 尽力清理：测试结束回收连接
	return c.(*net.TCPConn), s.(*net.TCPConn)
}

// TestUnderlyingTCP 验证能从裸 TCP、TLS 外壳里找到真正的 TCP 连接，找不到时返回 nil。
func TestUnderlyingTCP(t *testing.T) {
	client, server := tcpPair(t)
	if got := underlyingTCP(server); got != server {
		t.Fatalf("裸 TCP 应原样返回，得到 %v", got)
	}
	if got := underlyingTCP(tls.Server(server, &tls.Config{})); got != server {
		t.Fatalf("TLS 外壳应剥到底层 TCP，得到 %v", got)
	}
	a, b := net.Pipe()
	defer a.Close() // 尽力清理：测试结束回收管道
	defer b.Close() // 尽力清理：测试结束回收管道
	if got := underlyingTCP(a); got != nil {
		t.Fatalf("内存管道没有底层 TCP，得到 %v", got)
	}
	_ = client
}

// newFlagSession 构造只带合并写配置和一条真实 TCP 连接的会话，供套接字选项测试使用。
func newFlagSession(server *net.TCPConn, ms int) *session {
	cfg := ServerConfig{Merge: func() MergeConfig { return MergeConfig{MergeWriteMS: ms} }}
	return &session{conn: &netx.Conn{Conn: server}, srv: &Server{cfg: cfg}}
}

// TestSetSocketFlagsAnyPlatform 验证各平台上设置套接字选项都不会出错或 panic，
// 连接是隧道内存管道时直接跳过。
func TestSetSocketFlagsAnyPlatform(t *testing.T) {
	_, server := tcpPair(t)
	for _, ms := range []int{-1, 0, 100} {
		newFlagSession(server, ms).setSocketFlags()
	}
	a, b := net.Pipe()
	defer a.Close() // 尽力清理：测试结束回收管道
	defer b.Close() // 尽力清理：测试结束回收管道
	(&session{conn: &netx.Conn{Conn: a}, srv: &Server{cfg: ServerConfig{Merge: func() MergeConfig { return MergeConfig{MergeWriteMS: 100} }}}}).setSocketFlags()
}
