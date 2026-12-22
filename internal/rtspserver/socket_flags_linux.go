//go:build linux

package rtspserver

import (
	"net"
	"syscall"
)

// applyMergeSocketFlags 关掉 TCP_NODELAY 并打开 TCP_CORK。官方版在 Linux 上给每次发送加 MSG_MORE，
// 内核会把这些数据攒到凑满一个报文或者最多 200ms 再发；Go 的写调用没有逐次的 MSG_MORE，用 TCP_CORK 得到同样的效果。
// 设置失败只影响发送节奏，不影响正确性，所以忽略错误。
func applyMergeSocketFlags(c *net.TCPConn) {
	_ = c.SetNoDelay(false) // 尽力清理：失败只影响发送节奏
	raw, err := c.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_CORK, 1) // 尽力清理：失败只影响发送节奏
	}) // 尽力清理：失败只影响发送节奏
}
