package rtmp

import (
	"net"
	"syscall"
)

// setCork 控制 Linux 的持续小包合并；播放历史 GOP 期间关闭，之后开启。
// 通过 Control 临时使用描述符，避免并发关闭后误改其他连接。
func setCork(tcp *net.TCPConn, enabled bool) error {
	value := 0
	if enabled {
		value = 1
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return err
	}
	var socketErr error
	if err := raw.Control(func(fd uintptr) {
		socketErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_CORK, value)
	}); err != nil {
		return err
	}
	return socketErr
}
