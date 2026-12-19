package httplive

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpclient"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/wsx"
)

const wsExampleKey = "dGhlIHNhbXBsZSBub25jZQ=="

// TestParseLive_schemaQuery 缺少匹配的直播协议时不处理请求。
func TestParseLive_schemaQuery(t *testing.T) {
	cfg := config.New()
	h := &Handler{cfg: cfg}
	req := httptest.NewRequest("GET", "/live/cam?schema=hls", nil)
	r, _ := httpxNewRequest(req) // 尽力清理：构造请求恒合法
	if _, _, ok := h.parseLive(r); ok {
		t.Fatal("应拒绝不支持的 schema")
	}
	req2 := httptest.NewRequest("GET", "/live/cam.live.flv?schema=rtmp", nil)
	r2, _ := httpxNewRequest(req2) // 尽力清理：构造请求恒合法
	if info, _, ok := h.parseLive(r2); !ok || info.Stream != "cam" {
		t.Fatalf("schema=rtmp 应识别: %+v %v", info, ok)
	}
}

// TestStreamProtocol 对外协议名随 TLS 与 WebSocket 变化。
func TestStreamProtocol(t *testing.T) {
	cfg := config.New()
	h := &Handler{cfg: cfg}
	req := httptest.NewRequest("GET", "/", nil)
	r, _ := httpxNewRequest(req) // 尽力清理：构造请求恒合法
	if h.streamProtocol(r) != "http" {
		t.Fatal("默认应为 http")
	}
	r.TLS = &tls.ConnectionState{}
	if h.streamProtocol(r) != "https" {
		t.Fatal("带 TLS 应为 https")
	}
	wsPlain := &httpx.Request{Request: httptest.NewRequest("GET", "/", nil), WebSocket: &wsx.Handshake{}}
	if h.streamProtocol(wsPlain) != "ws" {
		t.Fatal("WebSocket 应为 ws")
	}
	wsTLS := httptest.NewRequest("GET", "/", nil)
	wsTLS.TLS = &tls.ConnectionState{}
	if h.streamProtocol(&httpx.Request{Request: wsTLS, WebSocket: &wsx.Handshake{}}) != "wss" {
		t.Fatal("WSS 应为 wss")
	}
}

// TestConnectionClose 只有 HTTP/1.1 且客户端要求 close 时才在响应里带 Connection: close。
func TestConnectionClose(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.ProtoMajor, req.ProtoMinor = 1, 1
	req.Close = true
	r := &httpx.Request{Request: req}
	if !connectionClose(r) {
		t.Fatal("1.1 + Close 应为 true")
	}
	req2 := httptest.NewRequest("GET", "/", nil)
	req2.ProtoMajor, req2.ProtoMinor = 1, 0
	req2.Close = true
	r2 := &httpx.Request{Request: req2}
	if connectionClose(r2) {
		t.Fatal("1.0 不算客户端主动 close")
	}
}

// TestLocalAddr 从 LocalAddrContextKey 解析本端 IP 与端口。
func TestLocalAddr(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }() // 尽力清理：测试结束关闭监听
	req := httptest.NewRequest("GET", "/", nil)
	ctx := context.WithValue(req.Context(), http.LocalAddrContextKey, ln.Addr())
	req = req.WithContext(ctx)
	ip, port := localAddr(req)
	if ip != "127.0.0.1" || port == 0 {
		t.Fatalf("local=%s:%d", ip, port)
	}
}

// hookPlayDeny 返回配置为 on_play 一律拒绝的 Hook 客户端。
func hookPlayDeny(t *testing.T) *hook.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"code":-1,"msg":"deny"}`) // 尽力清理：测试桩固定拒绝
	}))
	t.Cleanup(srv.Close)
	cfg := config.New()
	overrides := map[string]string{
		"hook.enable": "1", "hook.retry": "0", "hook.timeoutSec": "1",
		"hook.on_play": srv.URL,
	}
	if _, err := cfg.Update(overrides, nil, filepath.Join(t.TempDir(), "hook.ini")); err != nil {
		t.Fatal(err)
	}
	return hook.New(cfg, httpclient.New())
}

// TestServeHTTP_authDeny on_play 拒绝时回 401。
func TestServeHTTP_authDeny(t *testing.T) {
	for _, ext := range []string{"flv", "ts", "mp4"} {
		t.Run(ext, func(t *testing.T) { checkauthDeny(t, ext) })
	}
}

// checkauthDeny 分别走三种直播入口，确保它们复用同一套鉴权和等流逻辑。
func checkauthDeny(t *testing.T, ext string) {
	cfg := config.New()
	hs := httpx.New(cfg)
	hc := hookPlayDeny(t)
	reg := media.NewRegistry(func() media.RegistryConfig {
		return media.RegistryConfig{MaxStreamWait: time.Second}
	})
	New(hs, cfg, hc, reg)
	stub := &liveStub{rg: nil}
	ms := media.NewSource(media.SchemaRTMP, media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "t"}, false, nil)
	ms.SetAttachment(stub)
	if err := reg.Register(ms); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }() // 尽力清理：测试结束关闭监听
	go func() { _ = hs.Serve(ln) }()  // 尽力清理：Serve 只在测试进程内跑
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ln.Addr().String()+"/live/t.live."+ext, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // 尽力清理：读完释放连接
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

// dialLiveWS 向 addr 发 WebSocket 升级请求，路径为 /live/{stream}.live.flv。
func dialLiveWS(t *testing.T, addr, stream string) (net.Conn, *bufio.Reader, *http.Response) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() }) // 尽力清理：测试结束关闭连接
	raw := "GET /live/" + stream + ".live.flv HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: " + wsExampleKey + "\r\n\r\n"
	if _, err := conn.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	return conn, br, resp
}
