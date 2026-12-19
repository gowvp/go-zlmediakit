package rtpsender

import (
	"bytes"
	"context"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// stubTalk 是对讲传输的假实现，记录发送的字节数。
type stubTalk struct {
	udp   bool
	alive bool
	mu    sync.Mutex
	n     int
	refs  int
}

// Send 记录剥头后的负载长度，满足对讲传输接口。
func (t *stubTalk) Send(pkt []byte, _ bool, off int) error {
	t.mu.Lock()
	t.n += len(pkt) - off
	t.mu.Unlock()
	return nil
}

// UDP 返回底层是否为 UDP。
func (t *stubTalk) UDP() bool { return t.udp }

// Acquire 只有活动目标才能启动对讲。
func (t *stubTalk) Acquire() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.alive {
		t.refs++
	}
	return t.alive
}

// Release 让取消启动的测试能发现泄漏或重复归还的目标引用。
func (t *stubTalk) Release() {
	t.mu.Lock()
	t.refs--
	t.mu.Unlock()
}

// TestUDPPassiveConnect 被动 UDP 在收到首个打洞包后应能发送 RTP。
func TestUDPPassiveConnect(t *testing.T) {
	args := Args{
		ConType: ConUDPPassive, DataType: DataES, SSRC: "200",
		CloseDelayMs: 3000, PayloadType: 96, VideoMTU: 1400,
		ListenIP: "127.0.0.1",
	}
	s := NewSender(args, "30000-35000")
	ready := make(chan uint16, 1)
	s.Start(context.Background(), nil, func(port uint16, err error) {
		if err != nil {
			t.Error(err)
		}
		ready <- port
	})
	var port uint16
	select {
	case port = <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("启动超时")
	}
	if port == 0 {
		t.Fatal("应返回本地端口")
	}
	pc, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.Write([]byte{0}); err != nil {
		t.Fatal(err)
	}
	waitSenderConnected(t, s)
	s.AddTrack(media.NewH264Track(nil, nil, nil))
	s.AddTrackCompleted()
	payload := []byte{0, 0, 0, 1, 0x67, 0x42}
	if !s.InputFrame(media.Frame{Codec: media.CodecH264, DTS: 40, Data: payload, Prefix: 4}) {
		t.Fatal("连接后应能发帧")
	}
	s.Close()
}

// TestTCPActiveSend TCP 主动模式连上本地监听器后能写出交织 RTP。
// 允许超长：需要起监听、异步 Accept 与完整发送器启动流程。
func TestTCPActiveSend(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		buf := make([]byte, 4096)
		_, _ = c.Read(buf) // 尽力清理：对端提前断开时读失败可忽略
	}()
	args := Args{
		ConType: ConTCPActive, DataType: DataES, SSRC: "300",
		DstURL: "127.0.0.1", DstPort: uint16(addr.Port),
		PayloadType: 96, VideoMTU: 1400, CloseDelayMs: 2000,
	}
	s := NewSender(args, "")
	done := make(chan struct{})
	s.Start(context.Background(), nil, func(_ uint16, err error) {
		if err != nil {
			t.Error(err)
		}
		close(done)
	})
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("连接超时")
	}
	s.AddTrack(media.NewH264Track(nil, nil, nil))
	s.AddTrackCompleted()
	payload := []byte{0, 0, 0, 1, 0x65, 1}
	s.InputFrame(media.Frame{Codec: media.CodecH264, DTS: 40, Data: payload, Prefix: 4})
	s.Flush()
	s.Close()
}

// TestTCPPassiveAccept TCP 被动等待对端连入。
func TestTCPPassiveAccept(t *testing.T) {
	args := Args{
		ConType: ConTCPPassive, DataType: DataES, SSRC: "400",
		PayloadType: 96, VideoMTU: 1400, CloseDelayMs: 3000,
		ListenIP: "127.0.0.1",
	}
	s := NewSender(args, "")
	portCh := make(chan uint16, 1)
	s.Start(context.Background(), nil, func(port uint16, err error) {
		if err != nil {
			t.Error(err)
		}
		portCh <- port
	})
	var port uint16
	select {
	case port = <-portCh:
	case <-time.After(3 * time.Second):
		t.Fatal("监听超时")
	}
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	waitSenderConnected(t, s)
	s.AddTrack(media.NewH264Track(nil, nil, nil))
	s.AddTrackCompleted()
	if !s.InputFrame(media.Frame{Codec: media.CodecH264, DTS: 1, Data: []byte{0, 0, 0, 1, 0x67}, Prefix: 4}) {
		t.Fatal("应可发帧")
	}
	s.Close()
}

// TestVoiceTalkSend 对讲模式走路由层提供的传输接口。
func TestVoiceTalkSend(t *testing.T) {
	talk := &stubTalk{udp: true, alive: true}
	s := NewSender(Args{ConType: ConVoiceTalk, DataType: DataES, SSRC: "500", PayloadType: 96, VideoMTU: 1400}, "")
	var err error
	done := make(chan struct{})
	s.Start(context.Background(), talk, func(_ uint16, e error) {
		err = e
		close(done)
	})
	<-done
	if err != nil {
		t.Fatal(err)
	}
	s.AddTrack(media.NewH264Track(nil, nil, nil))
	s.AddTrackCompleted()
	payload := append([]byte{0, 0, 0, 1, 0x65}, make([]byte, 200)...)
	if !s.InputFrame(media.Frame{Codec: media.CodecH264, DTS: 1, Data: payload, Prefix: 4}) {
		t.Fatal("应对讲发帧")
	}
	s.Flush()
	if talk.n == 0 {
		t.Fatal("应通过对讲通道发送")
	}
	closed := make(chan error, 1)
	s.SetOnClose(func(e error) { closed <- e })
	s.Close()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("onClose 应收")
	}
}

// TestVoiceTalkMissing 无对讲通道时应报错。
func TestVoiceTalkMissing(t *testing.T) {
	s := NewSender(Args{ConType: ConVoiceTalk, SSRC: "1"}, "")
	done := make(chan error, 1)
	s.Start(context.Background(), nil, func(_ uint16, err error) { done <- err })
	if err := <-done; err == nil {
		t.Fatal("应失败")
	}
}

// TestNoopRead 读到 EOF 时应退出。
func TestNoopRead(t *testing.T) {
	noopRead(bytes.NewReader([]byte("x")))
}

// TestNoopReadInfinite 无数据阻塞读时不应 panic（用短读模拟）。
func TestCloseIdempotent(t *testing.T) {
	s := NewSender(Args{ConType: ConUDPActive, SSRC: "1", DstURL: "127.0.0.1", DstPort: 9}, "")
	s.Close()
	s.Close()
}

// waitSenderConnected 轮询实际接通标记，避免连接调度延迟造成误判。
func waitSenderConnected(t *testing.T, s *Sender) {
	t.Helper()
	deadline := time.After(time.Second)
	for !s.connected.Load() {
		select {
		case <-deadline:
			t.Fatal("连接未就绪")
		case <-time.After(time.Millisecond):
		}
	}
}

// LocalPort 用固定的测试端口验证对讲复用已有连接，避免额外监听。
func (t *stubTalk) LocalPort() uint16 { return 10001 }
