package webrtc

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gowvp/go-zlmediakit/internal/config"
)

// TestKeeperReconnect 让信令对端主动断开，确认新连接会再次注册，删除后真的收到注销请求。
func TestKeeperReconnect(t *testing.T) {
	rooms := NewRoomManager(t.Context(), config.New())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	registered := make(chan *websocket.Conn, 2)
	srv := keeperTestServer(t, ctx, registered)
	defer srv.Close()
	key := strings.TrimPrefix(srv.URL, "http://")
	if err := rooms.AddKeeper(ctx, key, "room", false); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		select {
		case conn := <-registered:
			if i == 0 {
				if err := conn.CloseNow(); err != nil {
					t.Fatal(err)
				}
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err := rooms.DeleteKeeper(ctx, key); err != nil {
		t.Fatal(err)
	}
	if len(rooms.ListKeepers()) != 0 {
		t.Fatal("删除后仍有保活任务")
	}
}

// TestKeeperReject 只有事务号匹配的应答才能完成请求，拒绝后不能留下虚假注册。
func TestKeeperReject(t *testing.T) {
	rooms := NewRoomManager(t.Context(), config.New())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow() // 尽力清理：拒绝后释放连接
		var msg map[string]string
		if err := wsjson.Read(t.Context(), conn, &msg); err != nil {
			t.Error(err)
			return
		}
		id := msg["transaction_id"]
		msg["transaction_id"] = "wrong"
		msg["class"] = "accept"
		if err := wsjson.Write(t.Context(), conn, msg); err != nil {
			t.Error(err)
			return
		}
		msg["transaction_id"] = id
		msg["class"] = "reject"
		msg["reason"] = "room id conflict"
		if err := wsjson.Write(t.Context(), conn, msg); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	err := rooms.AddKeeper(t.Context(), strings.TrimPrefix(srv.URL, "http://"), "room", false)
	if err == nil || err.Error() != "register refuses by server, reason: room id conflict" || len(rooms.ListKeepers()) != 0 {
		t.Fatal(err)
	}
}

// keeperTestServer 核对注册帧格式和事务号，把每次实际握手的连接交给测试控制。
func keeperTestServer(t *testing.T, ctx context.Context, registered chan<- *websocket.Conn) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/signaling" {
			t.Error(r.URL.Path)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow() // 尽力清理：测试主动中断或注销后释放连接
		for {
			var msg map[string]any
			if err := wsjson.Read(ctx, conn, &msg); err != nil {
				return
			}
			tx, ok := msg["transaction_id"].(string)
			valid := msg["method"] == "register" || msg["method"] == "unregister"
			if !valid || !ok || len(msg) != 4 || msg["room_id"] != "room" || msg["class"] != "request" || len(tx) != 32 {
				t.Error(msg)
				return
			}
			msg["class"] = "accept"
			if msg["method"] == "register" {
				msg["ice_servers"] = []map[string]string{{"url": "stun:127.0.0.1:3478?transport=udp"}}
			}
			if err := wsjson.Write(ctx, conn, msg); err != nil {
				t.Error(err)
				return
			}
			if msg["method"] == "unregister" {
				return
			}
			registered <- conn
		}
	}))
}
