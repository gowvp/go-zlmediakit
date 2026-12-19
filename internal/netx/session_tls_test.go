package netx

import (
	"crypto/tls"
	"net"
	"testing"
)

// TestRawFDTLS 只透过 TLS 查看已有描述符，内存管道和已关闭的系统套接字都必须回退。
func TestRawFDTLS(t *testing.T) {
	cli, srv := tcpPair(t)
	wrapped := tls.Client(cli, &tls.Config{})
	if actual, want := rawFD(wrapped), rawFD(cli); actual < 0 || actual != want {
		t.Errorf("TLS 描述符 %d，期望 %d", actual, want)
	}
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	if fd := rawFD(tls.Server(srv, &tls.Config{})); fd != -1 {
		t.Errorf("已关闭套接字得到 %d", fd)
	}
	a, b := net.Pipe()
	defer func() {
		_ = a.Close() // 尽力清理：释放管道读端
		_ = b.Close() // 尽力清理：释放管道写端
	}()
	if fd := rawFD(tls.Client(a, &tls.Config{})); fd != -1 {
		t.Errorf("内存管道得到 %d", fd)
	}
}
