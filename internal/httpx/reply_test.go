package httpx

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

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
