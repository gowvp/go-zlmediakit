package wsclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// startEchoServer 启动回显文字的 WebSocket 测试服务。
func startEchoServer(t *testing.T, proto string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{proto}})
		if err != nil {
			return
		}
		defer c.Close(websocket.StatusInternalError, "") //nolint:errcheck // 尽力清理：测试服务端连接
		typ, msg, err := c.Read(r.Context())
		if err != nil {
			return
		}
		if err := c.Write(r.Context(), typ, msg); err != nil {
			t.Error(err)
		}
	}))
}

// TestDial_echo 测试客户端连接与文本帧全双工回显。
func TestDial_echo(t *testing.T) {
	srv := startEchoServer(t, "chat")
	t.Cleanup(srv.Close)
	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := Dial(ctx, url, DialOptions{Protocol: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }() // 尽力清理：测试连接
	if err := conn.Write(ctx, websocket.MessageText, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	typ, data, err := conn.Read(ctx)
	if err != nil || typ != websocket.MessageText || string(data) != "hi" {
		t.Fatalf("typ=%v data=%q err=%v", typ, data, err)
	}
}
