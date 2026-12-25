//go:build linux || darwin

package rtmp

import (
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// mergeTestConn 从实际监听器取得会话连接，保留 netx 的发送超时，让状态回复也经过真实 TCP。
func mergeTestConn(t *testing.T, secure bool) (*netx.Conn, *net.TCPConn, net.Conn) {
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
	rawPeer := peer
	t.Cleanup(func() {
		if err := rawPeer.Close(); err != nil {
			t.Error(err)
		}
	})
	c := recv(t, accepted)
	tcp := c.Conn.(*net.TCPConn)
	if secure {
		peer = wrapMergeTLS(t, c, peer)
	}
	return c, tcp, peer
}

// wrapMergeTLS 在本机完成 TLS 握手，让测试验证 RTMPS 选项落在加密层下面的 TCP 连接上。
func wrapMergeTLS(t *testing.T, c *netx.Conn, peer net.Conn) net.Conn {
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
	return client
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
			c, tcp, peer := mergeTestConn(t, secure)
			t.Logf("测试客户端地址 %s", peer.LocalAddr())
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

// TestMergeSocketFlagsReplayBeforeMerge 验证历史批次先沿低延迟连接送出，
// 实时包即使在重放期间到达也不能被算进历史窗口；再次 Play 也必须恢复该顺序。
func TestMergeSocketFlagsReplayBeforeMerge(t *testing.T) {
	c, tcp, peer := mergeTestConn(t, false)
	cfg := DefaultConfig()
	cfg.MergeWriteMS = 300
	s := newSession(NewServer(cfg, nil), c)
	defer s.cancel()
	defer s.stopPlaying()
	src := &testPlaySource{meta: Object{}, rg: ring.New[*Packet](ring.DefaultMaxSize, 1, nil)}
	for turn := range 2 {
		key := &Packet{Type: TypeVideo, Timestamp: uint32(turn * 100), Payload: []byte{0x17, 1, 0, 0, 0, 0, 0, 0, 1, 0x65}}
		audio := &Packet{Type: TypeAudio, Timestamp: key.Timestamp, Payload: []byte{0xaf, 1, 0x11}}
		live := &Packet{Type: TypeVideo, Timestamp: key.Timestamp + 40, Payload: []byte{0x27, 1, 0, 0, 0, 0, 0, 0, 1, 0x41}}
		src.rg.WriteBatch([]*Packet{key, audio}, true)
		beforePlay := s.totalBytes
		if err := s.sendPlayResponse("", src); err != nil {
			t.Fatal(err)
		}
		checkNoDelay(t, tcp, true)
		s.flush() // 正常会话循环在命令处理完成后刷出状态和配置。
		readMergeBytes(t, peer, int(s.totalBytes-beforePlay))
		src.rg.Write(live, false)
		for i, want := range []*Packet{key, audio, live} {
			checkReplayPacket(t, s, tcp, peer, i, want)
		}
	}
}

// lazyTestPlaySource 让真实 RTMP 会话使用主动订阅，同时保留旧 Source 接口。
type lazyTestPlaySource struct{ *testPlaySource }

// SubscribeSessionPlayback 建立主动队列。
func (s *lazyTestPlaySource) SubscribeSessionPlayback() SessionSubscription {
	return s.rg.LazySubscribe(ring.SubOptions{QueueSize: 1024})
}

// PrepareSessionPlayback 测试源无需冷转换，沿用普通配置头发送。
func (s *lazyTestPlaySource) PrepareSessionPlayback() (SessionPlaybackSnapshot, bool) {
	return SessionPlaybackSnapshot{}, false
}

// TestLazyPlaybackReplayBeforeMerge 验证主动队列真实 TCP/TLS 的历史与实时消息顺序、关闭清理及发送模式。
func TestLazyPlaybackReplayBeforeMerge(t *testing.T) {
	for _, secure := range []bool{false, true} {
		t.Run(map[bool]string{false: "TCP", true: "TLS"}[secure], func(t *testing.T) {
			c, tcp, peer := mergeTestConn(t, secure)
			cfg := DefaultConfig()
			cfg.MergeWriteMS = 300
			cfg.Secure = secure
			s := newSession(NewServer(cfg, nil), c)
			defer s.cancel()
			defer s.stopPlaying()
			src := &lazyTestPlaySource{&testPlaySource{meta: Object{}, rg: ring.New[*Packet](ring.DefaultMaxSize, 1, nil)}}
			key := &Packet{Type: TypeVideo, Payload: []byte{0x17, 1, 0, 0, 0, 0, 0, 0, 1, 0x65}}
			audio := &Packet{Type: TypeAudio, Payload: []byte{0xaf, 1, 0x11}}
			live := &Packet{Type: TypeVideo, Timestamp: 40, Payload: []byte{0x27, 1, 0, 0, 0, 0, 0, 0, 1, 0x41}}
			src.rg.WriteBatch([]*Packet{key, audio}, true)
			before := s.totalBytes
			if err := s.sendPlayResponse("", src); err != nil {
				t.Fatal(err)
			}
			if s.subC != nil || s.subReady == nil {
				t.Fatal("会话没有选择主动读取")
			}
			checkNoDelay(t, tcp, true)
			s.flush()
			readMergeBytes(t, peer, int(s.totalBytes-before))
			src.rg.Write(live, false)
			for i, want := range []*Packet{key, audio, live} {
				checkReplayPacket(t, s, tcp, peer, i, want)
			}
			s.stopPlaying()
			if src.rg.Readers() != 0 || s.subReady != nil {
				t.Fatal("会话退出未释放读者")
			}
		})
	}
}

// checkReplayPacket 比较历史与实时包的实际网络字节，并确认首批结束才切换套接字。
func checkReplayPacket(t *testing.T, s *session, tcp *net.TCPConn, peer net.Conn, i int, want *Packet) {
	t.Helper()
	before := s.totalBytes
	var it packetItem
	if s.lazySub != nil {
		select {
		case <-s.subReady:
			var ok, closed bool
			it, ok, closed = s.lazySub.Pull()
			if !ok || closed {
				t.Fatal("主动订阅未返回预期数据")
			}
		case <-time.After(waitLimit):
			t.Fatal("主动订阅等待超时")
		}
	} else {
		it = <-s.subC
	}
	if it.Data != want {
		t.Fatalf("重放顺序: 第 %d 包 %v，期望 %v", i, it.Data, want)
	}
	s.onPlayItem(it, true)
	s.flush()
	if s.closing || s.totalBytes <= before {
		t.Fatalf("第 %d 包未写出", i)
	}
	csid := chunkVideo
	if want.Type == TypeAudio {
		csid = chunkAudio
	}
	wire, _, err := appendMessage(nil, want.Type, streamMedia, want.Payload, want.Timestamp, csid, s.chunkSizeOut)
	if err != nil {
		t.Fatal(err)
	}
	got := readMergeBytes(t, peer, int(s.totalBytes-before))
	if !bytes.Equal(got, wire) {
		t.Fatalf("第%d包实际网络消息不一致: %x != %x", i, got, wire)
	}
	checkNoDelay(t, tcp, i == 0)
}

// readMergeBytes 从真实客户端读取已经发出的完整消息。
func readMergeBytes(t *testing.T, peer net.Conn, n int) []byte {
	t.Helper()
	if err := peer.SetReadDeadline(time.Now().Add(waitLimit)); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, n)
	if _, err := io.ReadFull(peer, got); err != nil {
		t.Fatal(err)
	}
	return got
}
