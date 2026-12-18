package httpx

import (
	"net/http"
	"strings"
	"testing"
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
