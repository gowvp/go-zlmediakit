package rtspserver

import (
	"bytes"
	"errors"
	"net"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// readTrace records actual requested socket read lengths; normal I/O still uses the real socket.
type readTrace struct {
	net.Conn
	sizes chan int
}

func (r *readTrace) Read(p []byte) (int, error) {
	select {
	case r.sizes <- len(p):
	default:
	}
	return r.Conn.Read(p)
}

// TestControlReadBuffer verifies actual wire handshakes keep viewers on small buffers,
// publishers promote to the existing large buffer, and RTP still arrives intact.
func TestControlReadBuffer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	reg := media.NewRegistry(nil)
	srv := NewServer(ServerConfig{Media: reg, MaxRTPSize: 10, Transport: -1, Merge: func() MergeConfig { return MergeConfig{LowLatency: true} }})
	traces := make(chan chan int, 2)
	tcp := netx.NewTCPServer(netx.NewRegistry(), srv.TCPOptions(), func(c *netx.Conn) {
		ch := make(chan int, 64)
		c.Conn = &readTrace{Conn: c.Conn, sizes: ch}
		traces <- ch
		srv.Serve(c)
	})
	done := make(chan error, 1)
	go func() { done <- tcp.Serve(ln) }()
	t.Cleanup(func() {
		_ = ln.Close()
		if err := tcp.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
		if err := <-done; err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})
	addr := ln.Addr().String()
	url := "rtsp://" + addr + "/live/buffer"
	pub, err := rtspwire.NewPublisher(addr, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	pubTrace := <-traces
	if !pub.Announce(testSDP) || pub.SetupAll(testSDP) != 1 || !pub.Record() {
		t.Fatal(pub.Steps)
	}
	if got := <-pubTrace; got != controlReadSize {
		t.Fatalf("初始读缓冲 %d", got)
	}
	promoted := false
	for len(pubTrace) > 0 {
		n := <-pubTrace
		promoted = promoted || n == readSize
	}
	if !promoted {
		t.Fatal("推流会话未恢复完整读取缓冲")
	}
	player := subscribe(t, addr, url)
	viewTrace := <-traces
	seen := 0
	for len(viewTrace) > 0 {
		n := <-viewTrace
		seen++
		if n != controlReadSize {
			t.Fatalf("观看者仍分配大读取缓冲 %d", n)
		}
	}
	if seen == 0 {
		t.Fatal("未观测观看者握手读取")
	}
	data := []byte{0x80, 0xe0, 0, 1, 0, 0, 0, 7, 1, 2, 3, 4, 0x65, 1, 2}
	if err := pub.SendInterleaved(0, data); err != nil {
		t.Fatal(err)
	}
	if got := readMedia(t, player); !bytes.Equal(got.Data, data) {
		t.Fatal("缓冲调整后RTP内容改变")
	}
}
