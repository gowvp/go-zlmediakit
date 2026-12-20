package webrtc

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/pion/turn/v5"
)

// TestTURNAuth 用真实 TCP 分配检查错误凭据、关闭分配和正常服务，避免只验证鉴权回调。
// 允许超长：每组凭据独立建立并关闭完整的 TURN 服务和客户端。
func TestTURNAuth(t *testing.T) {
	for _, tc := range []struct {
		user, pass  string
		enabled, ok bool
	}{
		{"other", "secret", true, false}, {"alice", "wrong", true, false}, {"alice", "secret", false, false}, {"alice", "secret", true, true},
	} {
		t.Run(tc.user+tc.pass, func(t *testing.T) {
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := ln.Addr().(*net.TCPAddr)
			if err := ln.Close(); err != nil {
				t.Fatal(err)
			}
			srv, err := listenTURN("127.0.0.1", Settings{IceTCPPort: uint16(addr.Port), IceUfrag: "alice", IcePwd: "secret", EnableTurn: tc.enabled}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close() // 尽力清理：释放本轮监听
			conn, err := net.DialTimeout("tcp4", addr.String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close() // 尽力清理：关闭测试连接
			client, err := turn.NewClient(&turn.ClientConfig{TURNServerAddr: addr.String(), Username: tc.user, Password: tc.pass, Conn: turn.NewSTUNConn(conn)})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if err = client.Listen(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			relay, err := client.AllocateWithContext(ctx)
			if relay != nil {
				defer relay.Close() // 尽力清理：归还中继
			}
			if (err == nil) != tc.ok || ctx.Err() != nil {
				t.Fatalf("分配结果 %v，期望成功 %v", err, tc.ok)
			}
		})
	}
}
