package httplive

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// liveStub 是注册到 media.Source 上的假 RTMP 源，只推送一个音频标签后关环。
type liveStub struct {
	rg *ring.Ring[*rtmp.Packet]
}

// MetaData 表示测试流不带元数据。
func (s *liveStub) MetaData() (any, bool) { return nil, false }

// ConfigFrames 不预置配置帧。
func (s *liveStub) ConfigFrames(func(*rtmp.Packet)) {}

// Subscribe 等读取端就绪再发一条音频标签并结束，避免定时关闭导致漏包。
func (s *liveStub) Subscribe() *ring.Subscriber[*rtmp.Packet] {
	sub := s.rg.Subscribe(ring.SubOptions{NoCache: true})
	s.rg.Write(&rtmp.Packet{Type: rtmp.TypeAudio, Payload: []byte{0xaf}}, true)
	s.rg.Close()
	return sub
}

// Type 实现 media.Origin。
func (s *liveStub) Type() media.OriginType { return media.OriginRTMPPush }

// URL 实现 media.Origin。
func (s *liveStub) URL() string { return "" }

// Sock 实现 media.Origin。
func (s *liveStub) Sock() *media.SockInfo { return nil }

// Close 实现 media.Origin。
func (s *liveStub) Close() bool { return true }

// TestServeHTTP_flvHead 有流时 HTTP-FLV 返回 200、无 Content-Length，正文以 FLV 头开头。
// 允许超长：起监听、注册假流、发请求与读响应须按顺序写在同一用例里，拆开会丢时序。
func TestServeHTTP_flvHead(t *testing.T) {
	cfg := config.New()
	hs := httpx.New(cfg)
	reg := media.NewRegistry(func() media.RegistryConfig {
		return media.RegistryConfig{MaxStreamWait: time.Second}
	})
	New(hs, cfg, nil, reg)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }() // 尽力清理：测试结束关闭监听
	go func() { _ = hs.Serve(ln) }()  // 尽力清理：Serve 只在测试进程内跑
	stub := &liveStub{rg: ring.New[*rtmp.Packet](4, 1, nil)}
	ms := media.NewSource(media.SchemaRTMP, media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "t"}, false, nil)
	ms.SetAttachment(stub)
	if err := reg.Register(ms); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ln.Addr().String()+"/live/t.live.flv", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // 尽力清理：读完响应释放连接
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	cl := resp.Header.Get("Content-Length")
	if cl != "" {
		t.Fatalf("直播响应不应带 Content-Length，实际 %q 头 %+v", cl, resp.Header)
	}
	rd := bufio.NewReader(resp.Body)
	var head [3]byte
	if _, err := io.ReadFull(rd, head[:]); err != nil || string(head[:]) != "FLV" {
		t.Fatalf("头 %v err %v", head, err)
	}
	rest, err := io.ReadAll(rd)
	if err != nil {
		t.Fatal(err)
	}
	if len(rest) < 4 {
		t.Fatalf("FLV 头后续太短 %d", len(rest))
	}
}

// TestServeHTTP_notFound 测试流不存在时等待超时返回 404。
func TestServeHTTP_notFound(t *testing.T) {
	for _, ext := range []string{"flv", "ts", "mp4"} {
		t.Run(ext, func(t *testing.T) { checknotFound(t, ext) })
	}
}

// checknotFound 分别走三种直播入口，确保它们复用同一套鉴权和等流逻辑。
func checknotFound(t *testing.T, ext string) {
	cfg := config.New()
	hs := httpx.New(cfg)
	reg := media.NewRegistry(func() media.RegistryConfig {
		return media.RegistryConfig{MaxStreamWait: 10 * time.Millisecond}
	})
	New(hs, cfg, nil, reg)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }() // 尽力清理：测试结束关闭监听
	go func() { _ = hs.Serve(ln) }()  // 尽力清理：测试进程内运行

	resp, err := http.Get("http://" + ln.Addr().String() + "/live/none.live." + ext)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // 尽力清理：释放响应体
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("期望 404，实际 %d", resp.StatusCode)
	}
}

// TestServeHTTP_attachmentMismatch 测试已注册流的附件不是 rtmp.Source 时回退。
func TestServeHTTP_attachmentMismatch(t *testing.T) {
	cfg := config.New()
	hs := httpx.New(cfg)
	reg := media.NewRegistry(func() media.RegistryConfig {
		return media.RegistryConfig{MaxStreamWait: 10 * time.Millisecond}
	})
	New(hs, cfg, nil, reg)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }() // 尽力清理：测试结束关闭监听
	go func() { _ = hs.Serve(ln) }()  // 尽力清理：测试进程内运行

	ms := media.NewSource(media.SchemaRTMP, media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "bad"}, false, nil)
	_ = reg.Register(ms) // 尽力清理：注册空附件流

	resp, err := http.Get("http://" + ln.Addr().String() + "/live/bad.live.flv")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // 尽力清理：释放响应体
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("期望 404，实际 %d", resp.StatusCode)
	}
}
