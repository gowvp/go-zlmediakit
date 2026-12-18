//go:build linux || darwin

package netx

import "syscall"

// reuseControl 在套接字创建后、绑定前打开 SO_REUSEADDR 和 SO_REUSEPORT，
// 让多个套接字能绑定同一个 UDP 端口，和官方版的多线程监听方式一致。
func reuseControl(_, _ string, c syscall.RawConn) error {
	var sockErr error
	err := c.Control(func(fd uintptr) {
		for _, opt := range [...]int{syscall.SO_REUSEADDR, soReusePort} {
			if sockErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, opt, 1); sockErr != nil {
				return
			}
		}
	})
	if err != nil {
		return err
	}
	return sockErr
}
