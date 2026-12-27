//go:build linux || darwin

package rtpserver

import (
	"net"
	"strconv"
	"syscall"
	"testing"
)

// udpBuffer 检查内核实际采用的接收缓冲，防止配置赋值成功却没有设置套接字。
func udpBuffer(t *testing.T, conn *net.UDPConn) int {
	t.Helper()
	raw, err := conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var got int
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		got, sockErr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
	}); err != nil {
		t.Fatal(err)
	}
	if sockErr != nil {
		t.Fatal(sockErr)
	}
	return got
}

// TestConfigUDPBuffer 在同一系统上比较两档缓冲与禁用值，避免假定内核不会取整、翻倍或截断。
// 每组用独立的本地 UDP 服务和对照套接字，按多路复用入口取得实际接收端。
func TestConfigUDPBuffer(t *testing.T) {
	var small int
	for _, size := range []int{0, 4096, 65536} {
		ref, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer ref.Close() // 尽力清理：释放对照端口
		if size > 0 {
			if err := ref.SetReadBuffer(size); err != nil {
				t.Fatal(err)
			}
		}
		m := newMgr(t, nil, map[string]string{"rtp_proxy.udp_recv_socket_buffer": strconv.Itoa(size)})
		open(t, m, Params{Multiplex: true})
		got, want := udpBuffer(t, m.find(testTuple).pair.rtp.(*net.UDPConn)), udpBuffer(t, ref)
		t.Logf("配置 %d，内核值 %d，对照 %d", size, got, want)
		if got != want {
			t.Fatalf("接收端缓冲 %d，期望 %d", got, want)
		}
		if size == 4096 {
			small = got
		}
		if size == 65536 && got <= small {
			t.Fatalf("两档缓冲未拉开，实际 %d 和 %d", small, got)
		}
	}
}
