//go:build linux || darwin

package rtmp

import (
	"crypto/tls"
	"net"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// mergeTestConn 从实际监听器取得会话连接，保留 netx 的发送超时，让状态回复也经过真实 TCP。
func mergeTestConn(t *testing.T, secure bool) (*netx.Conn, *net.TCPConn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan *netx.Conn, 1)
	stop := make(chan struct{})
	srv := netx.NewTCPServer(netx.NewRegistry(), netx.TCPOptions{}, func(c *netx.Conn) { accepted <- c; <-stop })
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		close(stop)
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
		if err := recv(t, done); err != nil {
			t.Error(err)
		}
	})
	peer, err := net.DialTimeout("tcp", ln.Addr().String(), waitLimit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := peer.Close(); err != nil {
			t.Error(err)
		}
	})
	c := recv(t, accepted)
	tcp := c.Conn.(*net.TCPConn)
	if secure {
		wrapMergeTLS(t, c, peer)
	}
	return c, tcp
}

// wrapMergeTLS 在本机完成 TLS 握手，让测试验证 RTMPS 选项落在加密层下面的 TCP 连接上。
func wrapMergeTLS(t *testing.T, c *netx.Conn, peer net.Conn) {
	t.Helper()
	key, err := tls.LoadX509KeyPair("../../default.pem", "../../default.pem")
	if err != nil {
		t.Fatal(err)
	}
	server := tls.Server(c.Conn, &tls.Config{Certificates: []tls.Certificate{key}})
	client := tls.Client(peer, &tls.Config{InsecureSkipVerify: true}) // 仅连接本测试创建的本机监听器。
	done := make(chan error, 1)
	go func() { done <- client.HandshakeContext(t.Context()) }()
	if err := server.HandshakeContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := recv(t, done); err != nil {
		t.Fatal(err)
	}
	c.Conn = server
}

// checkNoDelay 从内核读取真实选项，避免只检查配置字段就通过。
func checkNoDelay(t *testing.T, tcp *net.TCPConn, want bool) {
	t.Helper()
	raw, err := tcp.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var got int
	var socketErr error
	if err := raw.Control(func(fd uintptr) {
		got, socketErr = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_NODELAY)
	}); err != nil {
		t.Fatal(err)
	}
	if socketErr != nil || (got != 0) != want {
		t.Fatalf("TCP_NODELAY=%d，期望开启=%t，错误 %v", got, want, socketErr)
	}
}

// TestMergeSocketFlags 在建立连接后才设置窗口，分别检查推流、播放和失败回复是否修改这条连接。
func TestMergeSocketFlags(t *testing.T) {
	for _, mode := range []string{"publish", "play", "deny", "negative", "zero"} {
		t.Run(mode, func(t *testing.T) {
			secure := mode == "play"
			c, tcp := mergeTestConn(t, secure)
			cfg := config.New()
			s := newSession(NewServerFunc(func() Config { return ConfigFrom(cfg.Snapshot(), secure) }, nil), c)
			defer s.cancel()
			window := "400"
			if mode == "negative" {
				window = "-1"
			}
			if mode == "zero" {
				window = "0"
			}
			if _, err := cfg.Update(map[string]string{"general.mergeWriteMS": window}, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
				t.Fatal(err)
			}
			checkNoDelay(t, tcp, true)
			switch mode {
			case "play":
				src := &testPlaySource{meta: Object{}, rg: ring.New[*Packet](ring.DefaultMaxSize, 1, nil)}
				defer s.stopPlaying()
				for range 2 {
					if err := s.sendPlayResponse("", src); err != nil {
						t.Fatal(err)
					}
				}
			case "deny":
				if err := s.sendPlayResponse("denied", nil); err != nil {
					t.Fatal(err)
				}
			default:
				s.onPublishResult(true, streamMedia, newRecPublisher(0), nil)
			}
			checkNoDelay(t, tcp, mode != "publish" && mode != "play")
		})
	}
}
