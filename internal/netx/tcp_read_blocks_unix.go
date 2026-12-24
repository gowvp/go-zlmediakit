//go:build linux || darwin

package netx

import (
	"io"
	"net"
	"os"
	"syscall"
)

type tcpBlockReader struct{ raw syscall.RawConn }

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
