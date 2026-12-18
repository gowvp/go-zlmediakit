package wsx

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// rfcKey 是 RFC 6455 第 1.3 节的示例 key，对应的 Accept 是 rfcAccept。
const (
	rfcKey    = "dGhlIHNhbXBsZSBub25jZQ=="
	rfcAccept = "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
	// waitTimeout 是等待某个事件的上限，只让失败的用例不挂死。
	waitTimeout = 5 * time.Second
)

// TestAcceptKey_RFC6455 Accept 的计算和 RFC 示例一致；官方版对非 base64 的 key 也照算（金样 TestWS_keyIsNotBase64）。
func TestAcceptKey_RFC6455(t *testing.T) {
	cases := map[string]string{
		rfcKey:                     rfcAccept,
		"not base64 \u4e2d\u6587!": "4sZVC88aD5RCokoUoGWeViPqYso=",
	}
	for key, want := range cases {
		if got := AcceptKey(key); got != want {
			t.Errorf("AcceptKey(%q) = %q, want %q", key, got, want)
		}
	}
}

// TestParseHandshake_Key 只要 Sec-WebSocket-Key 非空就是 WebSocket，不看 Upgrade、Connection、Version；Protocol 整段回显。
func TestParseHandshake_Key(t *testing.T) {
	h := http.Header{}
	h.Set("Sec-WebSocket-Key", rfcKey)
	hs, ok := ParseHandshake(h)
	if !ok || hs.Accept != rfcAccept || hs.Protocol != "" {
		t.Fatalf("hs=%+v ok=%v", hs, ok)
	}
	h.Set("Sec-WebSocket-Version", "8")
	h.Set("Sec-WebSocket-Protocol", "chat, superchat")
	hs, ok = ParseHandshake(h)
	if !ok || hs.Protocol != "chat, superchat" {
		t.Fatalf("hs=%+v ok=%v", hs, ok)
	}
}

// TestParseHandshake_MissingOrEmptyKey 缺 key 或 key 为空都不是 WebSocket。
func TestParseHandshake_MissingOrEmptyKey(t *testing.T) {
	h := http.Header{}
	h.Set("Upgrade", "websocket")
	h.Set("Connection", "Upgrade")
	if _, ok := ParseHandshake(h); ok {
		t.Fatal("缺 key 不应是 WebSocket")
	}
	h.Set("Sec-WebSocket-Key", "")
	if _, ok := ParseHandshake(h); ok {
		t.Fatal("空 key 不应是 WebSocket")
	}
	if _, ok := ParseHandshake(nil); ok {
		t.Fatal("nil 头不应是 WebSocket")
	}
}

// TestParseHandshake_OddKeys 奇怪的 key 都照样接受：非 base64、中文、超长、首尾空格（空格被头解析去掉，这里不再额外处理）。
func TestParseHandshake_OddKeys(t *testing.T) {
	for _, key := range []string{"abc", "\u4e2d\u6587", strings.Repeat("k", 100000), "!!!!"} {
		h := http.Header{}
		h.Set("Sec-WebSocket-Key", key)
		hs, ok := ParseHandshake(h)
		if !ok || hs.Accept != AcceptKey(key) {
			t.Errorf("key %.10q: ok=%v accept=%q", key, ok, hs.Accept)
		}
	}
}

// TestHandshake_Headers 响应头：Upgrade、Connection、Accept，有子协议时多一个 Protocol。
func TestHandshake_Headers(t *testing.T) {
	h := Handshake{Accept: rfcAccept}.Headers()
	if h.Get("Upgrade") != "websocket" || h.Get("Connection") != "Upgrade" || h.Get("Sec-WebSocket-Accept") != rfcAccept {
		t.Fatalf("headers=%v", h)
	}
	if _, ok := h["Sec-Websocket-Protocol"]; ok {
		t.Fatal("没有子协议时不应带 Protocol")
	}
	h = Handshake{Accept: rfcAccept, Protocol: "a, b"}.Headers()
	if h.Get("Sec-WebSocket-Protocol") != "a, b" {
		t.Fatalf("headers=%v", h)
	}
}

// startUpgradeServer 起一个 HTTP 服务：握手成功就升级，升级后先写一个二进制帧再等对端动作；返回地址。
func startUpgradeServer(t *testing.T, extra http.Header, after func(*Conn)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hs, ok := ParseHandshake(r.Header)
		if !ok {
			http.NotFound(w, r)
			return
		}
		c, err := Upgrade(w, hs, extra)
		if err != nil {
			t.Errorf("Upgrade: %v", err)
			return
		}
		after(c)
	}))
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

// dialUpgrade 发一条升级请求并读回响应头，返回连接、读缓冲和响应的状态行与头。
func dialUpgrade(t *testing.T, addr string, extraReq string) (net.Conn, *bufio.Reader, *http.Response) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() }) // 尽力清理：测试结束关闭连接
	req := "GET /live/a.live.flv HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: " + rfcKey + "\r\n" + extraReq + "\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	return conn, br, resp
}

// TestUpgrade_101 升级成功：回 101，带握手头和调用方给的额外头，之后同一条连接上能收到二进制帧。
func TestUpgrade_101(t *testing.T) {
	extra := http.Header{"Cache-Control": {"no-store"}, "Server": {"test"}}
	addr := startUpgradeServer(t, extra, func(c *Conn) {
		defer c.Close()
		if err := c.WriteBinary([]byte("hello")); err != nil {
			t.Errorf("WriteBinary: %v", err)
		}
	})
	_, br, resp := dialUpgrade(t, addr, "Sec-WebSocket-Protocol: chat, superchat\r\n")
	if resp.StatusCode != 101 || resp.Header.Get("Sec-WebSocket-Accept") != rfcAccept ||
		resp.Header.Get("Sec-WebSocket-Protocol") != "chat, superchat" || resp.Header.Get("Upgrade") != "websocket" ||
		resp.Header.Get("Connection") != "Upgrade" || resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Server") != "test" {
		t.Fatalf("resp=%+v", resp)
	}
	hd, err := ReadHeader(br)
	if err != nil || hd.Opcode != OpBinary || hd.Len != 5 || !hd.Fin {
		t.Fatalf("hd=%+v err=%v", hd, err)
	}
}

// TestUpgrade_NotHijackable 响应写入器不能接管连接时返回错误，不写任何响应。
func TestUpgrade_NotHijackable(t *testing.T) {
	rec := httptest.NewRecorder()
	if _, err := Upgrade(rec, Handshake{Accept: rfcAccept}, nil); err == nil {
		t.Fatal("应返回错误")
	}
	if rec.Body.Len() != 0 || rec.Code != http.StatusOK {
		t.Fatalf("不应写任何响应：code=%d body=%q", rec.Code, rec.Body.String())
	}
}

// TestUpgrade_ClientHangsUp 升级后客户端立刻断开，服务端的读循环收到错误退出，不会卡住。
func TestUpgrade_ClientHangsUp(t *testing.T) {
	done := make(chan error, 1)
	addr := startUpgradeServer(t, nil, func(c *Conn) {
		defer c.Close()
		done <- c.Serve()
	})
	conn, _, resp := dialUpgrade(t, addr, "")
	if resp.StatusCode != 101 {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	_ = conn.Close() // 尽力清理：这里就是要主动断开
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("应返回错误")
		}
	case <-time.After(waitTimeout):
		t.Fatal("Serve 没有退出")
	}
}
