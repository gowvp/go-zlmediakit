package rtspserver

import (
	"bytes"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// readTrace records actual requested socket read lengths; normal I/O still uses the real socket.
type readTrace struct {
	net.Conn
	sizes chan int
}

// Read 沿用连接的正常读取语义并记录或借用本次缓冲，保持截止时间与字节统计。
func (r *readTrace) Read(p []byte) (int, error) {
	select {
	case r.sizes <- len(p):
	default:
	}
	return r.Conn.Read(p)
}

// TestControlReadBuffer verifies actual wire handshakes keep viewers on small buffers,
// publishers promote to the existing large buffer, and RTP still arrives intact.
// TestControlReadBuffer 验证观看与发布的读取档位、长控制报文、粘连和真实RTP播放。
// 允许超长：握手、身份变化、长控制粘连和实际RTP在同一组连接中验证。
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
		_ = ln.Close() // 尽力清理：关闭测试连接，可能已经关闭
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
	seenInitial, seenViewer := false, false
	for len(viewTrace) > 0 {
		n := <-viewTrace
		switch n {
		case controlReadSize:
			if seenViewer {
				t.Fatal("已识别的观看者恢复了握手缓冲")
			}
			seenInitial = true
		case viewerReadSize:
			seenViewer = true
		default:
			t.Fatalf("观看者分配异常读取缓冲 %d", n)
		}
	}
	if !seenInitial || !seenViewer {
		t.Fatal("未观测观看者握手8KiB→确认身份4KiB")
	}
	// 单次4KiB读取不代表报文上限：长头、80KiB正文及后续请求在同一TCP写入中跨越多个读取块。
	longClient, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer longClient.Close()
	longTrace := <-traces
	if err := longClient.Write(rtspwire.Request("DESCRIBE", url, 80, nil, "")); err != nil {
		t.Fatal(err)
	}
	if r, err := longClient.ReadResponse(3 * time.Second); err != nil || r.Status != 200 {
		t.Fatalf("观看DESCRIBE失败: %v %+v", err, r)
	}
	long := rtspwire.Request("OPTIONS", url, 81, [][2]string{{"X-Large", strings.Repeat("x", 16*1024)}}, strings.Repeat("y", 80*1024))
	if err := longClient.Write(append(long, rtspwire.Request("OPTIONS", url, 82, nil, "")...)); err != nil {
		t.Fatal(err)
	}
	for _, cseq := range []string{"81", "82"} {
		r, err := longClient.ReadResponse(3 * time.Second)
		if err != nil || r.Status != 200 {
			t.Fatalf("长报文之后连接失效：%+v %v", r, err)
		}
		if got, ok := r.Header("CSeq"); !ok || got != cseq {
			t.Fatalf("长报文分帧错位：CSeq=%s want=%s", got, cseq)
		}
	}
	seenSmall := false
	for len(longTrace) > 0 {
		n := <-longTrace
		seenSmall = seenSmall || n == viewerReadSize
	}
	if !seenSmall {
		t.Fatal("长请求没有使用已识别的4KiB观看缓冲")
	}
	data := []byte{0x80, 0xe0, 0, 1, 0, 0, 0, 7, 1, 2, 3, 4, 0x65, 1, 2}
	if err := pub.SendInterleaved(0, data); err != nil {
		t.Fatal(err)
	}
	if got := readMedia(t, player); !bytes.Equal(got.Data, data) {
		t.Fatal("缓冲调整后RTP内容改变")
	}
}
