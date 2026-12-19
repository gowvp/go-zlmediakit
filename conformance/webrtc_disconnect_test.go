package conformance

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gowvp/go-zlmediakit/conformance/harness"
	pion "github.com/pion/webrtc/v4"
)

// reconnectWindow 覆盖 Go 版两次重连间隔，官方版在此窗口内应保持摘除状态。
const reconnectWindow = 2500 * time.Millisecond

// 允许超长：同一条连接的注册、摘除、重连和删除需要按顺序核验。
// TestRTCKeeperDisconnect 由真实 WebSocket 服务端强制断开连接，确认列表先摘除再按各自约定恢复。
func TestRTCKeeperDisconnect(t *testing.T) {
	c := rtcCase(t, nil)
	oracle := c.Server().Target() == harness.TargetOracle
	host, port, clients := rtcKeeperProbe(t, oracle)
	res := rtpQuery(t, c, "addWebrtcRoomKeeper", "server_host", host, "server_port", port, "room_id", "disconnect", "ssl", "0")
	if res["code"] != float64(0) {
		t.Fatal(res)
	}
	var first *websocket.Conn
	select {
	case first = <-clients:
	case <-time.After(rtcDeadline):
		t.Fatal("没有收到注册")
	}
	key := net.JoinHostPort(host, port)
	rtcKeeperListed(t, c, key)
	if err := first.CloseNow(); err != nil {
		t.Fatal(err)
	}
	rtcKeeperOffline(t, c)
	select {
	case next := <-clients:
		if oracle || next == first {
			t.Fatal("重连行为异常")
		}
		rtcKeeperListed(t, c, key)
		t.Log("Go 版再次完成注册，列表恢复")
		if v := rtpQuery(t, c, "delWebrtcRoomKeeper", "room_key", key); v["code"] != float64(0) {
			t.Fatal(v)
		}
	case <-time.After(reconnectWindow):
		if !oracle {
			t.Fatal("Go 版未重连")
		}
		if v := rtpQuery(t, c, "delWebrtcRoomKeeper", "room_key", key); v["msg"] != "room_key not exist" || v["code"] != float64(-1) {
			t.Fatal(v)
		}
		t.Log("官方版摘除了 Keeper，观察窗口内没有重连")
	}
	roomDoc(c, "empty", rtpQuery(t, c, "listWebrtcRoomKeepers"))
}

// rtcKeeperListed 等待应答在 API 侧生效，校验恢复的任务仍指向原房间。
func rtcKeeperListed(t *testing.T, c *harness.Case, key string) {
	t.Helper()
	deadline := time.Now().Add(rtcDeadline)
	for {
		res := rtpQuery(t, c, "listWebrtcRoomKeepers")
		if rows, ok := res["data"].([]any); ok && len(rows) == 1 {
			m, ok := rows[0].(map[string]any)
			if ok && m["room_key"] == key && m["room_id"] == "disconnect" {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("注册未生效", res)
		}
		<-time.After(rtpPollInterval)
	}
}

// rtcKeeperOffline 在新连接建立前验证列表已移除失效任务，避免只验证最终状态。
func rtcKeeperOffline(t *testing.T, c *harness.Case) {
	t.Helper()
	deadline := time.Now().Add(rtcDeadline)
	for {
		res := rtpQuery(t, c, "listWebrtcRoomKeepers")
		if res["data"] == nil && res["code"] == float64(0) {
			roomDoc(c, "offline", res)
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("掉线后列表仍有任务", res)
		}
		<-time.After(rtpPollInterval)
	}
}

// rtcKeeperProbe 只在官方容器需要回连宿主机时监听所有网卡，Go 版只使用回环地址。
func rtcKeeperProbe(t *testing.T, oracle bool) (string, string, <-chan *websocket.Conn) {
	t.Helper()
	addr, host := "127.0.0.1:0", "127.0.0.1"
	if oracle {
		addr, host = "0.0.0.0:0", "host.docker.internal"
	}
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	clients := make(chan *websocket.Conn, 2)
	srv := &http.Server{ReadHeaderTimeout: rtcDeadline, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/signaling" {
			http.NotFound(w, r)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow() // 尽力清理：测试会主动断开第一条连接
		rtcKeeperAccept(t, conn, clients)
	})}
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
	})
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	}()
	return host, strconv.Itoa(ln.Addr().(*net.TCPAddr).Port), clients
}

// rtcKeeperAccept 逐条检查真实注册与注销帧，按同一事务号响应，保留连接供测试主动断开。
func rtcKeeperAccept(t *testing.T, conn *websocket.Conn, clients chan<- *websocket.Conn) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*rtcDeadline)
	defer cancel()
	for _, method := range []string{"register", "unregister"} {
		var msg map[string]any
		if err := wsjson.Read(ctx, conn, &msg); err != nil {
			if method == "register" {
				t.Error(err)
			}
			return
		}
		tx, ok := msg["transaction_id"].(string)
		if msg["class"] != "request" || msg["method"] != method || !ok || len(tx) != 32 {
			t.Error(msg)
			return
		}
		msg["class"] = "accept"
		if method == "register" {
			switch msg["room_id"] {
			case "disconnect":
				msg["ice_servers"] = []map[string]string{{"url": "turn:127.0.0.1:3478?transport=udp", "ufrag": "user", "pwd": "pass"}}
			case "empty":
				msg["ice_servers"] = []any{}
			}
		}
		if err := wsjson.Write(ctx, conn, msg); err != nil {
			t.Error(err)
			return
		}
		if method == "register" {
			select {
			case clients <- conn:
			case <-ctx.Done():
				return
			}
		}
	}
}

// TestRTCWHEPDelete 验证错令牌不会关闭会话，正确令牌释放订阅，重复删除已找不到原会话。
func TestRTCWHEPDelete(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0"), hlsOverlay("rtc", "timeoutSec", "2"))
	rtcPublisher(t, c)
	pc, offer := rtcPeer(t, pion.MimeTypeH264, "")
	r := rtcReceiver{pc, make(chan *pion.TrackRemote, 1)}
	pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { r.track <- tr })
	status, answer, loc := whipRequest(t, c.Server().HTTPBaseURL()+"/index/api/whep?app=rtp&stream=rtc18", offer)
	if status != 201 || loc == "" {
		t.Fatal("协商失败", status)
	}
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	rtcWaitReaders(t, c, 1)
	for i, url := range []string{loc + "wrong", loc, loc} {
		code, body, location := whipRequest(t, url, "")
		if location != "" {
			t.Fatal("不应返回新地址")
		}
		t.Logf("删除会话第 %d 次，HTTP %d", i+1, code)
		whipDoc(c, "delete", []any{code, body})
		if i == 0 {
			rtcWaitReaders(t, c, 1)
			rtcCapture(t, r)
		} else {
			rtcWaitReaders(t, c, 0)
		}
	}
}

// TestRTCKeeperNoICE 让对端接受事务但不提供可用的 ICE 列表，检查两个错误分支。
func TestRTCKeeperNoICE(t *testing.T) {
	c := rtcCase(t, nil)
	for _, id := range []string{"missing", "empty"} {
		host, port, clients := rtcKeeperProbe(t, c.Server().Target() == harness.TargetOracle)
		result := rtpQuery(t, c, "addWebrtcRoomKeeper", "server_host", host, "server_port", port, "room_id", id, "ssl", "0")
		if result["code"] != float64(-1) {
			t.Fatal(result)
		}
		roomDoc(c, id, result)
		select {
		case client := <-clients:
			_ = client.CloseNow() // 尽力清理：异常注册后立即释放测试连接
		case <-time.After(rtcDeadline):
			t.Fatal("未收到注册")
		}
	}
}
