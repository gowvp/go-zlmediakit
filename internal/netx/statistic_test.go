package netx

import (
	"io"
	"net"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/stat"
)

// TestStatisticNetwork 让一个 TCP 客户端连回本机，区分监听和两端套接字，同时验证 UDP 会话共用端口。
// 允许超长：监听、拨号、接收和逐个关闭要共用一张计数表，按真实连接顺序核对所有权。
func TestStatisticNetwork(t *testing.T) {
	stats := stat.NewRegistry()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := TrackListener(raw, nil, stats)
	defer func() {
		_ = ln.Close() // 尽力清理：异常退出时释放监听
	}()
	if extra, err := net.Listen("tcp", ln.Addr().String()); err == nil {
		_ = extra.Close() // 尽力清理：释放意外占用的端口
		t.Fatal("监听冲突未失败")
	}
	c := TrackClient(dial(t, ln.Addr().String()), stats)
	peer, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	r := NewRegistry()
	r.Stats = stats
	id, remove := r.Add(SessionInfo{Proto: UDP}, 0, func() {})
	got := stats.Snapshot()
	if got[stat.TcpServer] != 1 || got[stat.Socket] != 3 || got[stat.TcpSession] != 1 || got[stat.TcpClient] != 1 || got[stat.UdpSession] != 1 {
		t.Error(got)
	}
	if !r.Kick(id) || r.Kick(id) {
		t.Error("会话重复踢出")
	}
	remove()
	for _, obj := range []io.Closer{ln, c, peer} {
		if err := obj.Close(); err != nil {
			t.Error(err)
		}
		_ = obj.Close() // 尽力清理：重复关闭同一资源，检查计数只减一次
	}
	for k, n := range stats.Snapshot() {
		if n != 0 {
			t.Errorf("%s 剩余 %d", k, n)
		}
	}
}
