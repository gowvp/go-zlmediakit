package rtmp

import (
	"net"
	"syscall"
)

// enableCork 让 Linux 持续合并不满一段的数据，对应官方给这条连接之后的每次发送加 MSG_MORE。
// 通过 Control 临时使用描述符，避免并发关闭后误改其他连接。
func enableCork(tcp *net.TCPConn) error {
	raw, err := tcp.SyscallConn()
	if err != nil {
		return err
	}
	var socketErr error
	if err := raw.Control(func(fd uintptr) {
		socketErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_CORK, 1)
	}); err != nil {
		return err
	}
	return socketErr
}
