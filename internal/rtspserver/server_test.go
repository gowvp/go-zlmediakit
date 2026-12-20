package rtspserver

import (
	"bytes"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

const (
	// testSDP 只声明一条视频轨道，方便逐字节验证 RTP 转发。
	testSDP = "v=0\r\ns=Live\r\nt=0 0\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:trackID=0\r\n"
	// testWait 限制读包和等注销的时长。
	testWait = 3 * time.Second
)

// startServer 运行真实 TCP 会话，让并发检查覆盖监听、注册、订阅和断开。
func startServer(t *testing.T, groups *Multicast) (string, *media.Registry) {
	t.Helper()
	reg := media.NewRegistry(nil)
	srv := NewServer(ServerConfig{Multicast: groups, Media: reg, MaxRTPSize: 10, Transport: -1})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcp := netx.NewTCPServer(netx.NewRegistry(), srv.TCPOptions(), srv.Serve)
	done := make(chan error, 1)
	go func() { done <- tcp.Serve(ln) }()
	t.Cleanup(func() {
		_ = ln.Close() // 尽力清理：测试可能在接受连接前退出
		if err := tcp.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
		if err := <-done; err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})
	return ln.Addr().String(), reg
}

// 允许超长：同一条发布连接依次覆盖重复发布、双读者和断流回收。
// TestLivePacketAndCleanup 在两名读者和重复推流者同时存在时检查包内容及断流回收。
func TestLivePacketAndCleanup(t *testing.T) {
	addr, reg := startServer(t, nil)
	url := "rtsp://" + addr + "/live/test"
	pub, err := rtspwire.NewPublisher(addr, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = pub.Close() // 尽力清理：异常退出关闭推流端
	}()
	if !pub.Announce(testSDP) || pub.SetupAll(testSDP) != 1 || !pub.Record() {
		t.Fatal(pub.Steps)
	}
	duplicate, err := rtspwire.NewPublisher(addr, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = duplicate.Close() // 尽力清理：关闭被拒绝的连接
	}()
	if duplicate.Announce(testSDP) || duplicate.Steps[0].Status != 406 {
		t.Fatal(duplicate.Steps)
	}
	a, b := subscribe(t, addr, url), subscribe(t, addr, url)
	data := []byte{0x80, 0xe0, 0, 1, 0, 0, 0, 7, 1, 2, 3, 4, 0x65, 1, 2}
	if err := pub.SendInterleaved(0, data); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*rtspwire.Player{a, b} {
		for _, pt := range []byte{rtp.RTCPTypeSR, rtp.RTCPTypeSDES} {
			frame, err := p.ReadFrame(testWait)
			if err != nil || frame.Channel != 1 || len(frame.Data) < 8 || frame.Data[1] != pt || !bytes.Equal(frame.Data[4:8], data[8:12]) {
				t.Fatalf("RTCP 类型 %d，收到 %+v，错误 %v", pt, frame, err)
			}
		}
		f, err := p.ReadFrame(testWait)
		if err != nil || f.Channel != 0 || !bytes.Equal(f.Data, data) {
			t.Fatalf("RTP %x %v", f.Data, err)
		}
	}
	if err := pub.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ReadFrame(testWait); !errors.Is(err, io.EOF) {
		t.Fatalf("流结束后仍有媒体或本端先关闭 %v", err)
	}
	if reg.Find(media.SchemaRTSP, "", "live", "test") != nil {
		t.Fatal("发布者已断开，流仍在注册表中")
	}
}

// subscribe 独立完成播放握手，两个读者互不复用会话。
func subscribe(t *testing.T, addr, url string) *rtspwire.Player {
	t.Helper()
	p, err := rtspwire.NewPlayer(addr, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = p.Close() // 尽力清理：释放读者连接
	})
	sdp, base, err := p.Describe()
	if err != nil || sdp == "" {
		t.Fatalf("DESCRIBE %v %q", err, sdp)
	}
	if _, err := p.Setup(base+"trackID=0", 0); err != nil {
		t.Fatal(err)
	}
	if err := p.Play(url); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestRtspServer_OptionsSecure 确认 TLS 会话在管理接口使用正确的分类。
func TestRtspServer_OptionsSecure(t *testing.T) {
	if opt := NewServer(ServerConfig{Secure: true}).TCPOptions(); opt.Kind != SecureSessionKind {
		t.Fatal(opt.Kind)
	}
}
