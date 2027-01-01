package conformance

import (
	"bufio"
	"errors"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/conn"
)

// TestUDPProxyFixtureTeardownReset 验证第一次连接完成 TEARDOWN 后的 TCP reset 不应阻止夹具受理一次重试。
// 允许超长：同一测试需要完整操作第一连接、第二连接和退出，并在失败时记录夹具实际错误。
func TestUDPProxyFixtureTeardownReset(t *testing.T) {
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := l.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := l.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	p := &udpPeer{reject: "retry", done: make(chan error, 1)}
	go func() { p.done <- p.serve(l) }()
	defer func() {
		if t.Failed() {
			select {
			case err := <-p.done:
				t.Logf("夹具提前结束: %v", err)
			default:
			}
		}
	}()
	first := udpFixtureControl(t, l, base.Teardown, base.StatusOK)
	if err := first.SetLinger(0); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second := udpFixtureControl(t, l, base.Play, base.StatusMethodNotValidInThisState)
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-p.done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("夹具未退出")
	}
}

// udpFixtureControl 连接真正的 TCP socket，发送 RTSP 请求并验证对端响应。
func udpFixtureControl(t *testing.T, l *net.TCPListener, method base.Method, status base.StatusCode) *net.TCPConn {
	t.Helper()
	c, err := net.DialTCP("tcp4", nil, l.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close() // 尽力清理：测试提前退出时释放连接
	})
	if err = c.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	w := conn.NewConn(bufio.NewReader(c), c)
	uri, err := base.ParseURL("rtsp://127.0.0.1/live/none")
	if err != nil {
		t.Fatal(err)
	}
	if err = w.WriteRequest(&base.Request{Method: method, URL: uri, Header: base.Header{"CSeq": {"1"}}}); err != nil {
		t.Fatal(err)
	}
	res, err := w.ReadResponse()
	if err != nil {
		t.Fatalf("%s 响应: %v", method, err)
	}
	if res.StatusCode != status {
		t.Fatalf("%s 响应: %d, 期望 %d", method, res.StatusCode, status)
	}
	return c
}

// TestUDPProxyFixtureUnexpectedReset 保证 TEARDOWN 前的异常断线仍然被夹具报告，不允许静默重试。
func TestUDPProxyFixtureUnexpectedReset(t *testing.T) {
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := l.Close(); err != nil {
			t.Error(err)
		}
	})
	p := &udpPeer{reject: "retry", done: make(chan error, 1)}
	go func() { p.done <- p.serve(l) }()
	c := udpFixtureControl(t, l, base.Play, base.StatusOK)
	if err := c.SetLinger(0); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-p.done:
		if !errors.Is(err, syscall.ECONNRESET) {
			t.Fatalf("提前reset应为连接错误，实际 %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("夹具未报告提前reset")
	}
}
