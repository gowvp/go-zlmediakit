package rtspserver

import (
	"errors"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// TestPlayDeadlines 用虚拟时间检查每种会话实际生效的读期限，不用在真实网络上等超时。
func TestPlayDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const idle = 2 * time.Second
		srv := NewServer(ServerConfig{KeepAliveSeconds: 2})
		if got := srv.TCPOptions().SendTimeout; got != idle {
			t.Fatalf("慢客户端写超时 = %v", got)
		}
		c, peer := net.Pipe()
		defer func() {
			_ = c.Close()    // 尽力清理：释放会话端
			_ = peer.Close() // 尽力清理：释放对端
		}()
		s := newSession(srv, &netx.Conn{Conn: c})
		s.started = s.started.Add(-time.Second)
		checkReadExpiry(t, s, "握手", defaultKeepAlive-time.Second)
		s.id = "publisher"
		s.publisher, s.recording = true, true
		checkReadExpiry(t, s, "发布", idle)

		s = newSession(srv, &netx.Conn{Conn: c})
		s.id = "viewer"
		s.tracks = []*transport{{ready: true}}
		s.stopPlay = func() {}
		checkSilentRead(t, s, peer, idle)
		s.stopPlay = nil
		checkSilentRead(t, s, peer, idle)
		s.stopPlay = func() {}
		s.tracks[0].udp = &net.UDPConn{}
		checkReadExpiry(t, s, "UDP 播放", 4*idle)
	})
}

// checkReadExpiry 在管道上预设 netx 的默认读期限，验证播放策略是否延长或保留它。
func checkReadExpiry(t *testing.T, s *session, state string, want time.Duration) {
	t.Helper()
	start := time.Now()
	if err := s.conn.SetReadDeadline(start.Add(s.srv.TCPOptions().IdleTimeout)); err != nil {
		t.Fatal(err)
	}
	_, err := s.read(make([]byte, 1))
	if !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != want {
		t.Fatalf("%s 读耗时 %v，期望 %v，错误 %v", state, time.Since(start), want, err)
	}
}

// checkSilentRead 让对端跨过四倍保活时间再发数据，确保 TCP 观众和暂停观众都能继续会话。
func checkSilentRead(t *testing.T, s *session, peer net.Conn, idle time.Duration) {
	t.Helper()
	if err := s.conn.SetReadDeadline(time.Now().Add(idle)); err != nil {
		t.Fatal(err)
	}
	sent := make(chan error, 1)
	time.AfterFunc(5*idle, func() {
		_, err := peer.Write([]byte{1})
		sent <- err
	})
	if n, err := s.read(make([]byte, 1)); n != 1 || err != nil {
		t.Fatalf("TCP 播放读取 %d 字节，错误 %v", n, err)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
}
