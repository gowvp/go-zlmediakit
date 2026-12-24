//go:build linux || darwin

package netx

import (
	"io"
	"net"
	"os"
	"syscall"
)

type tcpBlockReader struct{ raw syscall.RawConn }

// newTCPBlockReader 仅在支持的平台和裸TCP连接上启用共享读取，其他路径保持标准读取。
func newTCPBlockReader(c net.Conn) TCPBlockReader {
	tcp, ok := c.(*net.TCPConn)
	if !ok {
		return nil
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return nil
	}
	return &tcpBlockReader{raw: raw}
}

// Read 沿用连接的正常读取语义并记录或借用本次缓冲，保持截止时间与字节统计。
func (r *tcpBlockReader) Read(p *TCPReadBlocks) ([]byte, error) {
	var b []byte
	var n int
	var readErr error
	err := r.raw.Read(func(fd uintptr) bool {
		b = p.take()
		for {
			n, readErr = syscall.Read(int(fd), b)
			if readErr != syscall.EINTR {
				break
			}
		}
		if readErr == syscall.EAGAIN || readErr == syscall.EWOULDBLOCK {
			p.Release(b)
			b = nil
			return false
		}
		return true
	})
	if err != nil {
		if b != nil {
			p.Release(b)
		}
		return nil, err
	}
	if readErr != nil {
		p.Release(b)
		return nil, os.NewSyscallError("read", readErr)
	}
	if n == 0 {
		p.Release(b)
		return nil, io.EOF
	}
	return b[:n], nil
}
