package rtmp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// TestClientPublisherError 验证本地媒体源拒绝写入时，调用者能拿到错误并且写入权已释放。
func TestClientPublisherError(t *testing.T) {
	rg := ring.New[*Packet](16, 1, nil)
	rg.Write(NewForwardedPacket(TypeVideo, []byte{0x17, 1, 0, 0, 0, 1}, 20), true)
	h := &clientTestHandler{src: &testPlaySource{meta: Object{"width": 320}, rg: rg}}
	port := startRTMP(t, NewServer(DefaultConfig(), h))
	pub := newRecPublisher(0)
	pub.writeErr = errors.New("本地源拒绝写入")
	ctx, cancel := context.WithTimeout(t.Context(), 2*clientWait)
	defer cancel()
	err := NewPuller(fmt.Sprintf("rtmp://127.0.0.1:%d/live/s", port)).PullTo(ctx, pub)
	if !errors.Is(err, pub.writeErr) {
		t.Fatal(err)
	}
	if hold := recv(t, pub.stops); hold != 0 {
		t.Fatalf("未释放写入权 %s", hold)
	}
}

// TestClientSourceDisconnect 服务器主动关闭后，即使本地源没有新包，推流也必须退出并退订。
func TestClientSourceDisconnect(t *testing.T) {
	pub := newRecPublisher(0)
	h := newRecHandler(pub)
	port := startRTMP(t, NewServer(DefaultConfig(), h))
	rg := ring.New[*Packet](16, 1, nil)
	frame := []byte{0x17, 1, 0, 0, 0, 1}
	rg.Write(NewForwardedPacket(TypeVideo, frame, 40), true)
	src := &testPlaySource{meta: Object{"width": 320}, rg: rg}
	ctx, cancel := context.WithTimeout(t.Context(), 2*clientWait)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- NewPusher(fmt.Sprintf("rtmp://127.0.0.1:%d/live/s", port)).PushFrom(ctx, src) }()
	if pkt := recv(t, pub.packets); !bytes.Equal(pkt.Payload, frame) || pkt.Timestamp != 40 {
		t.Fatalf("推流包错误 %+v", pkt)
	}
	recv(t, h.peers).Close()
	if err := recv(t, done); err == nil || ctx.Err() != nil || rg.Readers() != 0 {
		t.Fatalf("推流错误 %v，订阅数 %d", err, rg.Readers())
	}
}
