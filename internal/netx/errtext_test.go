package netx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// TestErrText_Table 用各平台通用的系统错误码，核对文字和上游 uv_errno.h 逐字一致，
// 同时验证被 net.OpError、os.SyscallError 包裹后仍能认出来。
func TestErrText_Table(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{syscall.ECONNREFUSED, "connection refused"},
		{syscall.ECONNRESET, "connection reset by peer"},
		{syscall.ECONNABORTED, "software caused connection abort"},
		{syscall.EPIPE, "broken pipe"},
		{syscall.EADDRINUSE, "address already in use"},
		{syscall.EADDRNOTAVAIL, "address not available"},
		{syscall.EACCES, "permission denied"},
		{syscall.EPERM, "operation not permitted"},
		{syscall.ETIMEDOUT, "connection timed out"},
		{syscall.EHOSTUNREACH, "host is unreachable"},
		{syscall.ENETUNREACH, "network is unreachable"},
		{syscall.EMFILE, "too many open files"},
		{syscall.EINVAL, "invalid argument"},
		{syscall.ENOTCONN, "socket is not connected"},
		{syscall.EBADF, "bad file descriptor"},
		{io.EOF, "end of file"},
		{io.ErrUnexpectedEOF, "end of file"},
		{os.ErrDeadlineExceeded, "connection timed out"},
		{net.ErrClosed, "bad file descriptor"},
		{&net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)}, "connection reset by peer"},
		{fmt.Errorf("包了一层: %w", syscall.EPIPE), "broken pipe"},
	}
	for _, c := range cases {
		if got := ErrText(c.err); got != c.want {
			t.Errorf("ErrText(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

// TestErrText_AgainUnification 在类 Unix 系统上，EWOULDBLOCK、EINPROGRESS、ENOBUFS 都按官方版归成 EAGAIN。
func TestErrText_AgainUnification(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 分支的 EAGAIN 归并见 errtext_windows_test.go")
	}
	for _, e := range []error{syscall.EAGAIN, syscall.EWOULDBLOCK, syscall.EINPROGRESS, syscall.ENOBUFS} {
		if got := ErrText(e); got != "resource temporarily unavailable" {
			t.Errorf("ErrText(%v) = %q", e, got)
		}
	}
}

// TestErrText_Unknown 查不到文字的系统错误码输出 "Unknown system error N"（类 Unix 取负数），
// 没有系统错误码的普通错误输出 "unknown error"。
func TestErrText_Unknown(t *testing.T) {
	want := "Unknown system error -99999"
	if runtime.GOOS == "windows" {
		want = "Unknown system error 99999"
	}
	if got := ErrText(syscall.Errno(99999)); got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if got := ErrText(errors.New("乱七八糟")); got != "unknown error" {
		t.Errorf("got %q", got)
	}
}

// TestErrText_Nil 空错误按官方版 uv_strerror(0) 输出 "Unknown system error 0"。
func TestErrText_Nil(t *testing.T) {
	if got := ErrText(nil); got != "Unknown system error 0" {
		t.Errorf("got %q", got)
	}
}

// TestErrText_DNS 域名解析错误映射到 libuv 的 EAI_* 文字。
func TestErrText_DNS(t *testing.T) {
	cases := []struct {
		err  *net.DNSError
		want string
	}{
		{&net.DNSError{IsNotFound: true}, "unknown node or service"},
		{&net.DNSError{IsTimeout: true}, "temporary failure"},
		{&net.DNSError{IsTemporary: true}, "temporary failure"},
		{&net.DNSError{}, "permanent failure"},
	}
	for _, c := range cases {
		if got := ErrText(c.err); got != c.want {
			t.Errorf("ErrText(%+v) = %q, want %q", c.err, got, c.want)
		}
	}
}

// TestErrText_AllTextsPresent 表里每个文字都和上游一致：抽查数量，防止漏抄或误删。
func TestErrText_AllTextsPresent(t *testing.T) {
	if got := len(uvTexts); got != 77 {
		t.Fatalf("uvTexts 条目数 = %d, want 77（上游 UV_ERRNO_MAP）", got)
	}
}

// TestErrText_RealRefused 真实的连接被拒：连一个刚关掉的端口。
func TestErrText_RealRefused(t *testing.T) {
	ln := listenLocal(t)
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err == nil {
		t.Skip("端口被别的进程占用了，无法制造连接被拒")
	}
	if got := ErrText(err); got != "connection refused" {
		t.Fatalf("got %q (%v)", got, err)
	}
}

// TestErrText_RealReset 真实的对端复位：linger 为 0 关闭会发 RST，读端得到「连接被复位」（个别系统表现为 EOF）。
func TestErrText_RealReset(t *testing.T) {
	cli, srv := tcpPair(t)
	if err := cli.(*net.TCPConn).SetLinger(0); err != nil {
		t.Fatal(err)
	}
	_ = cli.Close() // 尽力清理：linger 为 0 时关闭会让对端收到复位
	_, err := srv.Read(make([]byte, 1))
	if got := ErrText(err); got != "connection reset by peer" && got != "end of file" {
		t.Fatalf("got %q (%v)", got, err)
	}
}

// TestErrText_RealEOF 真实的对端正常关闭：读到 EOF。
func TestErrText_RealEOF(t *testing.T) {
	cli, srv := tcpPair(t)
	_ = cli.Close() // 尽力清理：正常关闭让对端读到 EOF
	_, err := srv.Read(make([]byte, 1))
	if got := ErrText(err); got != "end of file" {
		t.Fatalf("got %q (%v)", got, err)
	}
}

// TestErrText_RealDeadline 真实的读超时：截止时间到。
func TestErrText_RealDeadline(t *testing.T) {
	_, srv := tcpPair(t)
	if err := srv.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, err := srv.Read(make([]byte, 1))
	if got := ErrText(err); got != "connection timed out" {
		t.Fatalf("got %q (%v)", got, err)
	}
}

// listenLocal 在回环地址上随机端口监听，测试结束自动关闭。
func listenLocal(t *testing.T) net.Listener {
	t.Helper()
	ln, err := ListenTCP(context.Background(), "127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() }) // 尽力清理：测试结束，可能已被用例关闭
	return ln
}

// tcpPair 建立一对已连接的回环 TCP 连接（客户端、服务端），测试结束自动关闭。
func tcpPair(t *testing.T) (cli, srv net.Conn) {
	t.Helper()
	ln := listenLocal(t)
	type res struct {
		c   net.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := ln.Accept()
		ch <- res{c, err}
	}()
	cli, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	t.Cleanup(func() {
		_ = cli.Close() // 尽力清理：测试结束
		_ = r.c.Close() // 尽力清理：测试结束
	})
	return cli, r.c
}

// TestSockErrCode 各类网络错误要归到官方版 SockException 的错误码：
// 对端关闭 1、超时 2、被拒绝 3、被重置 4、域名解析失败 5，认不出的都是 255；被包裹后同样能认出来。
func TestSockErrCode(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"对端关闭", io.EOF, SockEOF},
		{"读到一半断开", io.ErrUnexpectedEOF, SockEOF},
		{"截止时间到", os.ErrDeadlineExceeded, SockTimeout},
		{"系统超时", syscall.ETIMEDOUT, SockTimeout},
		{"被拒绝", &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, SockRefused},
		{"被重置", fmt.Errorf("包了一层: %w", syscall.ECONNRESET), SockReset},
		{"域名不存在", &net.DNSError{Err: "no such host", Name: "x.invalid", IsNotFound: true}, SockDNS},
		{"域名临时失败", &net.DNSError{Err: "timeout", IsTimeout: true}, SockDNS},
		{"管道破裂", syscall.EPIPE, SockOther},
		{"认不出的错误", errors.New("乱七八糟"), SockOther},
		{"空错误", nil, SockOther},
	}
	for _, c := range cases {
		if got := SockErrCode(c.err); got != c.want {
			t.Errorf("%s: SockErrCode(%v) = %d, want %d", c.name, c.err, got, c.want)
		}
	}
}
