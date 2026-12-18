package httpx

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// closeWriteSpy 模拟登记过的 TCP 连接（internal/netx 的 TrackListener 包出来的就是这个形状）：
// 内嵌 *net.TCPConn，所以它不是 *net.TCPConn 本身，但仍有 CloseWrite；halfClosed 记下半关闭有没有发生。
type closeWriteSpy struct {
	*net.TCPConn
	halfClosed atomic.Bool
}

// CloseWrite 先记下半关闭发生了，再交给底层连接真正执行。
func (s *closeWriteSpy) CloseWrite() error {
	s.halfClosed.Store(true)
	return s.TCPConn.CloseWrite()
}

// spyListener 把接受到的每条 TCP 连接换成 closeWriteSpy，并交给 conns，让用例能查看它。
type spyListener struct {
	net.Listener
	conns chan *closeWriteSpy
}

// Accept 接受一条连接并包装成 closeWriteSpy；接受到的不是 TCP 连接时关掉它并返回错误。
func (l *spyListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tc, ok := c.(*net.TCPConn)
	if !ok {
		_ = c.Close() // 尽力清理：不是 TCP 连接，测试用不上
		return nil, fmt.Errorf("接受到的连接 %T 不是 *net.TCPConn", c)
	}
	spy := &closeWriteSpy{TCPConn: tc}
	l.conns <- spy
	return spy, nil
}

// TestWriteAndCloseHalfClosesWrappedTCPConn 覆盖：监听器把 TCP 连接包了一层（连接类型不再是 *net.TCPConn）时，
// 要求关闭的请求回完响应仍然先做 TCP 半关闭，对端才能在读完响应后立刻看到连接结束，而不是收到连接重置。
func TestWriteAndCloseHalfClosesWrappedTCPConn(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := &spyListener{Listener: raw, conns: make(chan *closeWriteSpy, 1)}
	s := New(loadConfig(t))
	done := make(chan error, 1)
	go func() { done <- s.Serve(ln) }()
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	out := exchange(t, raw.Addr().(*net.TCPAddr).Port, "GET /x HTTP/1.0\r\n\r\n")
	if !strings.HasPrefix(out, "HTTP/1.1 404 Not Found\r\n") {
		t.Fatalf("响应 = %q", out)
	}
	if !(<-ln.conns).halfClosed.Load() {
		t.Fatal("回完响应后应先对包装过的 TCP 连接做半关闭")
	}
}

// TestReplyDuplicateHeadersAndShutdown 调用方给的同名头（比如两个 Set-Cookie）都要原样发出；
// Shutdown 的响应头写 keep-alive 但发完后连接被关闭（读到 EOF 才返回）。
func TestReplyDuplicateHeadersAndShutdown(t *testing.T) {
	cfg := loadConfig(t)
	s, port := startServer(t, cfg)
	s.Handle(StageEvent, func(w http.ResponseWriter, r *Request) bool {
		s.Respond(w, r.Request, Reply{
			Status:   http.StatusOK,
			Headers:  []Header{{Name: "Set-Cookie", Value: "a=1"}, {Name: "Set-Cookie", Value: "b=2"}},
			Body:     []byte("x"),
			Shutdown: true,
		})
		return true
	})
	out := exchange(t, port, get("/dup"))
	if strings.Count(out, "Set-Cookie: ") != 2 || !strings.Contains(out, "Set-Cookie: a=1\r\n") || !strings.Contains(out, "Set-Cookie: b=2\r\n") {
		t.Errorf("两个 Set-Cookie 都应发出: %q", out)
	}
	if !strings.Contains(out, "Connection: keep-alive\r\n") {
		t.Errorf("Shutdown 的响应头应写 keep-alive: %q", out)
	}
}

// TestReplyBodyReader 用读取器当响应体：长度按 BodySize 声明，正文流式发出，读取器用完被关闭；
// 要断开连接的响应也走同一条路径。
func TestReplyBodyReader(t *testing.T) {
	s, port := startServer(t, loadConfig(t))
	var closed atomic.Int64
	s.Handle(StageEvent, func(w http.ResponseWriter, r *Request) bool {
		rc := &countClose{Reader: strings.NewReader("0123456789"), n: &closed}
		s.Respond(w, r.Request, Reply{Status: 200, ContentType: "text/plain", BodyReader: rc, BodySize: 4, Close: r.URL.Query().Get("c") == "1"})
		return true
	})
	out := exchange(t, port, get("/x", "Connection: close\r\n"))
	if !strings.Contains(out, "Content-Length: 4\r\n") || !strings.HasSuffix(out, "\r\n\r\n0123") {
		t.Errorf("保持连接的响应: %q", out)
	}
	out = exchange(t, port, get("/x?c=1", ""))
	if !strings.Contains(out, "Connection: close\r\n") || !strings.HasSuffix(out, "\r\n\r\n0123") {
		t.Errorf("断开连接的响应: %q", out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for closed.Load() != 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond) // 关闭发生在处理器返回前，轮询等它，不用固定等待
	}
	if got := closed.Load(); got != 2 {
		t.Errorf("读取器应被关闭 2 次，实际 %d", got)
	}
}

// countClose 是带关闭计数的读取器。
type countClose struct {
	io.Reader
	n *atomic.Int64
}

// Close 记一次关闭。
func (c *countClose) Close() error { c.n.Add(1); return nil }
