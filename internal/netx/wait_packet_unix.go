//go:build linux || darwin

package netx

import (
	"net"
	"syscall"
)

// WaitPacket 等待 UDP 套接字可读且不消费数据报。只用于首次收包前延迟分配大缓冲；
// 之后恢复普通 ReadFrom。普通 PacketConn 无法提供原始套接字时直接回到原读法。
func WaitPacket(pc net.PacketConn) error {
	if tracked, ok := pc.(*trackedPacket); ok {
		pc = tracked.PacketConn
	}
	c, ok := pc.(syscall.Conn)
	if !ok {
		return nil
	}
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var peekErr error
	err = raw.Read(func(fd uintptr) bool {
		// 非阻塞窥探一个字节，也不会吃掉零字节 UDP 数据报，RawConn.Read 负责等待 netpoll。
		var one [1]byte
		for {
			_, _, peekErr = syscall.Recvfrom(int(fd), one[:], syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
			if peekErr == syscall.EINTR {
				continue
			}
			return peekErr != syscall.EAGAIN && peekErr != syscall.EWOULDBLOCK
		}
	})
	if err != nil {
		return err
	}
	return peekErr
}
