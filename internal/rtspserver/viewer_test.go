package rtspserver

import (
	"net"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// loopbackSession 造一个带真实回环 TCP 连接和空来源的会话，只用来检查观看者登记，不跑信令。
func loopbackSession(t *testing.T) *session {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ln.Close() // 尽力清理：释放监听端口
	})
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.Close() // 尽力清理：释放客户端连接
	})
	server, ok := <-accepted
	if !ok {
		t.Fatal("没有接受到连接")
	}
	t.Cleanup(func() {
		_ = server.Close() // 尽力清理：释放服务端连接
	})
	s := newSession(NewServer(ServerConfig{}), &netx.Conn{Conn: server, ID: "1-9"})
	s.source = media.NewSource("rtsp", media.MediaTuple{App: "live", Stream: "viewer"}, false, nil)
	return s
}

// TestJoinViewers_idempotent 覆盖：同一个会话重复登记（PAUSE 后再 PLAY）只留一个观看者，identifier 不变；
// 注销后观看者清零，注销函数不会因为重复登记被覆盖而丢失。
func TestJoinViewers_idempotent(t *testing.T) {
	t.Parallel()
	s := loopbackSession(t)
	s.joinViewers()
	first := s.source.Players()
	if len(first) != 1 || first[0].Sock.Identifier != "1-9" {
		t.Fatalf("第一次登记后应有一个观看者，identifier 为 1-9：%+v", first)
	}
	s.joinViewers()
	again := s.source.Players()
	if len(again) != 1 || again[0].Sock.Identifier != first[0].Sock.Identifier {
		t.Fatalf("重复登记不应新增观看者或改变 identifier：%+v", again)
	}
	s.viewer()
	if left := s.source.Players(); len(left) != 0 {
		t.Fatalf("注销后应没有观看者，实际 %d 个", len(left))
	}
}
