//go:build linux

package rtspserver

import (
	"syscall"
	"testing"
)

// sockoptInt 读出套接字的一个整数选项。
func sockoptInt(t *testing.T, tcp interface {
	SyscallConn() (syscall.RawConn, error)
}, opt int) int {
	t.Helper()
	raw, err := tcp.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var val int
	var gerr error
	if err := raw.Control(func(fd uintptr) { val, gerr = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, opt) }); err != nil || gerr != nil {
		t.Fatalf("读取套接字选项失败 %v %v", err, gerr)
	}
	return val
}

// TestSetSocketFlagsLinux 验证只有 mergeWriteMS>0 才改套接字：窗口为 0 或负数时保持默认的 TCP_NODELAY 且不 cork，
// 窗口大于 0 时关掉 TCP_NODELAY 并打开 TCP_CORK。
func TestSetSocketFlagsLinux(t *testing.T) {
	for _, tc := range []struct {
		ms      int
		noDelay int
		cork    int
	}{{0, 1, 0}, {-1, 1, 0}, {100, 0, 1}} {
		_, server := tcpPair(t)
		newFlagSession(server, tc.ms).setSocketFlags()
		if got := sockoptInt(t, server, syscall.TCP_NODELAY); got != tc.noDelay {
			t.Fatalf("mergeWriteMS=%d TCP_NODELAY=%d，期望 %d", tc.ms, got, tc.noDelay)
		}
		if got := sockoptInt(t, server, syscall.TCP_CORK); got != tc.cork {
			t.Fatalf("mergeWriteMS=%d TCP_CORK=%d，期望 %d", tc.ms, got, tc.cork)
		}
	}
}
