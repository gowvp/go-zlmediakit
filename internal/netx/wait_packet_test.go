//go:build linux || darwin

package netx

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"runtime"
	"testing"
	"time"
)

// TestWaitPacketPreservesDatagram validates no consumption, no truncation, empty
// datagrams, wrapped sockets, runtime poller deadlines and close wakeup.
// TestWaitPacketPreservesDatagram 验证等待可读的空闲UDP不预分配媒体缓冲，也不改变数据报边界与内容。
// 允许超长：同一UDP套接字需连续验证等待、接收与数据报边界。
func TestWaitPacketPreservesDatagram(t *testing.T) {
	large := 60000
	if runtime.GOOS == "darwin" {
		large = 8192
	} // macOS默认UDP maxdgram约9KiB，不修改宿主sysctl。
	for _, size := range []int{0, large} {
		t.Run(map[int]string{0: "empty", large: "large"}[size], func(t *testing.T) {
			pc, err := ListenUDPPlain(context.Background(), "127.0.0.1", 0)
			if err != nil {
				t.Fatal(err)
			}
			defer pc.Close()
			tracked := TrackPacket(pc, func() {})
			sender, err := net.DialUDP("udp", nil, pc.LocalAddr().(*net.UDPAddr))
			if err != nil {
				t.Fatal(err)
			}
			defer sender.Close()
			wait := make(chan error, 1)
			go func() { wait <- WaitPacket(tracked) }()
			select {
			case err := <-wait:
				t.Fatalf("尚无数据报就返回 %v", err)
			case <-time.After(20 * time.Millisecond):
			}
			data := bytes.Repeat([]byte{0x91}, size)
			if n, err := sender.Write(data); err != nil || n != size {
				t.Fatalf("write %d %v", n, err)
			}
			select {
			case err := <-wait:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("未被数据报唤醒")
			}
			if err := tracked.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 65535)
			n, addr, err := tracked.ReadFrom(buf)
			if err != nil || n != size || addr.String() != sender.LocalAddr().String() || !bytes.Equal(buf[:n], data) {
				t.Fatalf("窥探消费或截断数据报，n=%d addr=%v err=%v", n, addr, err)
			}
		})
	}
}

// TestWaitPacketDeadlineAndClose 验证等待可读遵守截止时间和连接关闭。
func TestWaitPacketDeadlineAndClose(t *testing.T) {
	pc, err := ListenUDPPlain(context.Background(), "127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if err := pc.SetReadDeadline(time.Now().Add(30 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := WaitPacket(pc); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read deadline: %v", err)
	}
	if err := pc.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- WaitPacket(pc) }()
	if err := pc.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("close error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("close没有唤醒等待者")
	}
}
