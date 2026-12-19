package rtmp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// TestParseClientURL 测试各种 RTMP/RTMPS 地址格式的解析。
func TestParseClientURL(t *testing.T) {
	// 正常标准 URL
	u, err := ParseClientURL("rtmp://127.0.0.1/live/test")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if u.Scheme != "rtmp" || u.Host != "127.0.0.1" || u.Port != 1935 || u.App != "live" || u.Stream != "test" {
		t.Fatalf("解析字段不符: %+v", u)
	}

	// 自定义端口与 RTMPS
	u, err = ParseClientURL("rtmps://example.com:4433/app/stream")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if u.Scheme != "rtmps" || u.Host != "example.com" || u.Port != 4433 || u.App != "app" || u.Stream != "stream" {
		t.Fatalf("解析字段不符: %+v", u)
	}

	// 带鉴权信息与 query
	u, err = ParseClientURL("rtmp://admin:pass123@192.168.1.100:1936/live/stream?vhost=myvhost")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if u.User != "admin" || u.Password != "pass123" || u.Vhost != "myvhost" || u.Port != 1936 {
		t.Fatalf("解析字段不符: %+v", u)
	}

	// 非法路径或空串
	if _, err := ParseClientURL(""); err == nil {
		t.Fatal("空串应当报错")
	}
	if _, err := ParseClientURL("http://127.0.0.1/live/test"); err == nil {
		t.Fatal("非 rtmp/rtmps 协议应当报错")
	}
	if _, err := ParseClientURL("rtmp://127.0.0.1/onlyapp"); err == nil {
		t.Fatal("缺少 stream 路径应当报错")
	}
}

// clientMockSink 用于接收 Play 拉流数据。
type clientMockSink struct {
	meta   any
	dataCh chan []byte
	closed bool
}

// SetMetaData 接收并记录元数据。
func (s *clientMockSink) SetMetaData(meta any) error {
	s.meta = meta
	return nil
}

// WritePacket 记录拉到的数据包。
func (s *clientMockSink) WritePacket(typ uint8, timestamp uint32, payload []byte) error {
	select {
	case s.dataCh <- payload:
	default:
	}
	return nil
}

// Close 关闭接收端。
func (s *clientMockSink) Close() error {
	s.closed = true
	return nil
}

// clientMockSource 用于提供 Publish 推流数据。
type clientMockSource struct {
	data [][]byte
}

// MetaData 提供测试元数据。
func (s *clientMockSource) MetaData() (any, bool) {
	return Object{"width": 1280.0, "height": 720.0}, true
}

// ReadPacket 模拟读出一帧推流包。
func (s *clientMockSource) ReadPacket(ctx context.Context) (uint8, uint32, []byte, error) {
	if len(s.data) == 0 {
		return 0, 0, nil, io.EOF
	}
	p := s.data[0]
	s.data = s.data[1:]
	return TypeVideo, 0, p, nil
}

// testPlaySource 是给测试拉流用的简单媒体源。
type testPlaySource struct {
	meta Object
	rg   *ring.Ring[*Packet]
}

// MetaData 返回元数据。
func (s *testPlaySource) MetaData() (any, bool) {
	return s.meta, true
}

// ConfigFrames 空实现配置帧。
func (s *testPlaySource) ConfigFrames(fn func(*Packet)) {}

// Subscribe 订阅媒体包。
func (s *testPlaySource) Subscribe() Subscription {
	return s.rg.Subscribe(ring.SubOptions{})
}

// clientTestHandler 适配测试用的 Handler。
type clientTestHandler struct {
	pub *recPublisher
	src *testPlaySource
}

// Publish 注入测试 Publisher。
func (h *clientTestHandler) Publish(ctx context.Context, info MediaInfo, peer Peer) (Publisher, error) {
	return h.pub, nil
}

// AuthPlay 允许播放。
func (h *clientTestHandler) AuthPlay(ctx context.Context, info MediaInfo, peer Peer) error {
	return nil
}

// FindSource 查找测试源。
func (h *clientTestHandler) FindSource(ctx context.Context, info MediaInfo, peer Peer) (Source, error) {
	if h.src == nil {
		return nil, ErrStreamNotFound
	}
	return h.src, nil
}

// TestClient_PushAndPullRoundTrip 只回放服务器实际收到的包，避免预先填充环导致假阳性。
func TestClient_PushAndPullRoundTrip(t *testing.T) {
	pub := newRecPublisher(0)
	rg := ring.New[*Packet](16, 2, nil)
	handler := &clientTestHandler{pub: pub, src: &testPlaySource{meta: Object{"width": 1280}, rg: rg}}
	port := startRTMP(t, NewServer(DefaultConfig(), handler))
	addr := fmt.Sprintf("rtmp://127.0.0.1:%d/live/test1", port)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	data := []byte{0x17, 1, 0, 0, 0, 0, 0, 0, 1, 0x65}
	err := NewPusher(addr).Run(ctx, &clientMockSource{data: [][]byte{data}})
	if !errors.Is(err, io.EOF) {
		t.Fatalf("推流结束 %v", err)
	}
	pkt := recv(t, pub.packets)
	if pkt.Type != TypeVideo || !bytes.Equal(data, pkt.Payload) {
		t.Fatalf("推流数据 %v", pkt)
	}
	rg.Write(pkt, true)
	sink := &clientMockSink{dataCh: make(chan []byte, 1)}
	done := make(chan error, 1)
	go func() { done <- NewPuller(addr).Run(ctx, sink) }()
	if got := recv(t, sink.dataCh); !bytes.Equal(got, data) {
		t.Fatalf("收到 %x", got)
	}
	cancel()
	if err := recv(t, done); !errors.Is(err, context.Canceled) || !sink.closed {
		t.Fatalf("退出 %v 关闭 %t", err, sink.closed)
	}
}

// TestClient_DialFailed 测试连接失败时正确返回错误。
func TestClient_DialFailed(t *testing.T) {
	cli, err := NewClient("rtmp://127.0.0.1:59999/live/not_exist")
	if err != nil {
		t.Fatalf("创建客户端失败: %v", err)
	}
	defer cli.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	if err := cli.Dial(ctx); err == nil {
		t.Fatal("期望 Dial 报错，实际成功")
	}
}

// TestClient_PlayNotFound 测试拉取不存在的流服务端返回错误。
func TestClient_PlayNotFound(t *testing.T) {
	handler := &clientTestHandler{
		pub: newRecPublisher(0),
		src: nil, // 没有流
	}
	port := startRTMP(t, NewServer(DefaultConfig(), handler))
	srvURL := fmt.Sprintf("rtmp://127.0.0.1:%d/live/not_exist", port)

	puller := NewPuller(srvURL)
	sink := &clientMockSink{dataCh: make(chan []byte, 10)}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	err := puller.Run(ctx, sink)
	if err == nil || err.Error() != "play 失败:error NetStream.Play.StreamNotFound" {
		t.Fatalf("拉取不存在的流返回 %v", err)
	}
}

// TestClient_PusherAndPullerBadURL 测试非法 URL 初始化 Run 快速返回错误。
func TestClient_PusherAndPullerBadURL(t *testing.T) {
	badURL := "http://not-rtmp"
	p := NewPusher(badURL)
	if err := p.Run(context.Background(), &clientMockSource{}); err == nil {
		t.Fatal("Pusher 非法 URL 应当报错")
	}
	pl := NewPuller(badURL)
	if err := pl.Run(context.Background(), &clientMockSink{}); err == nil {
		t.Fatal("Puller 非法 URL 应当报错")
	}
}
