package rtmp

import (
	"net"
	"syscall"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// checkCork 从真实 Linux 套接字读取合并选项。
func checkCork(t *testing.T, tcp *net.TCPConn, want bool) {
	t.Helper()
	raw, err := tcp.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var got int
	var socketErr error
	if err := raw.Control(func(fd uintptr) {
		got, socketErr = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_CORK)
	}); err != nil {
		t.Fatal(err)
	}
	if socketErr != nil || (got != 0) != want {
		t.Fatalf("TCP_CORK=%d，期望开启=%t，错误 %v", got, want, socketErr)
	}
}

// TestMergeSocketFlagsLinuxReplayBeforeCork 验证历史发送前后内核选项与再次播放。
func TestMergeSocketFlagsLinuxReplayBeforeCork(t *testing.T) {
	c, tcp, peer := mergeTestConn(t, false)
	if peer == nil {
		t.Fatal("测试客户端未连接")
	}
	cfg := DefaultConfig()
	cfg.MergeWriteMS = 300
	s := newSession(NewServer(cfg, nil), c)
	defer s.cancel()
	defer s.stopPlaying()
	src := &testPlaySource{meta: Object{}, rg: ring.New[*Packet](ring.DefaultMaxSize, 1, nil)}
	for range 2 {
		src.rg.Write(&Packet{Type: TypeVideo, Payload: []byte{0x17, 1, 0, 0, 0, 0, 0, 0, 1, 0x65}}, true)
		if err := s.sendPlayResponse("", src); err != nil {
			t.Fatal(err)
		}
		checkCork(t, tcp, false)
		it := <-s.subC
		s.onPlayItem(it, true)
		checkCork(t, tcp, true)
	}
}
