package httpx

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/wsx"
)

const framingConflict = "POST /x HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\nContent-Length: 3\r\n\r\n3\r\nabc\r\n0\r\n\r\n"

// framingDial 创建带截止时间的本机测试连接。
func framingDial(t *testing.T, port int) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() }) // 尽力清理：测试连接已经用完
	if err = c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return c
}

// TestFramingObserverFragmentAndNoDispatch 验证分片冲突、纯传输编码与拒绝后不分发。
func TestFramingObserverFragmentAndNoDispatch(t *testing.T) {
	s, port := startServer(t, loadConfig(t))
	var dispatched atomic.Int32
	s.Handle(StageEvent, func(w http.ResponseWriter, r *Request) bool {
		dispatched.Add(1)
		s.Respond(w, r.Request, Reply{Status: 200})
		return true
	})
	for _, tc := range []struct{ wire, status string }{
		{framingConflict, "HTTP/1.1 400 Bad Request\r\n"},
		{strings.Replace(framingConflict, "Content-Length: 3\r\n", "Connection: close\r\n", 1), "HTTP/1.1 501 Not Implemented\r\n"},
		{strings.Replace(framingConflict, "Content-Length: 3\r\n", "cOnTeNt-LeNgTh: 3\r\nConnection: close\r\n", 1), "HTTP/1.1 400 Bad Request\r\n"},
	} {
		c := framingDial(t, port)
		for _, b := range []byte(tc.wire) {
			if _, err := c.Write([]byte{b}); err != nil {
				t.Fatal(err)
			}
		}
		out, err := io.ReadAll(c)
		if err != nil || !strings.HasPrefix(string(out), tc.status) || !bytes.Contains(out, []byte("Connection: close\r\n")) {
			t.Fatalf("status %s: %q %v", tc.status, out, err)
		}
	}
	if dispatched.Load() != 0 {
		t.Fatalf("invalid framing dispatched: %d", dispatched.Load())
	}
}

// TestFramingObserverPipelineAndBodyBoundary 验证正文中的伪请求头不会误判，下一个流水线请求仍独立拒绝。
func TestFramingObserverPipelineAndBodyBoundary(t *testing.T) {
	s, port := startServer(t, loadConfig(t))
	var dispatched atomic.Int32
	body := "body\r\nTransfer-Encoding: chunked\r\nContent-Length: 99\r\n\r\n"
	s.Handle(StageEvent, func(w http.ResponseWriter, r *Request) bool {
		dispatched.Add(1)
		got, err := io.ReadAll(r.Body)
		if err != nil || string(got) != body {
			t.Errorf("body: %q %v", got, err)
		}
		s.Respond(w, r.Request, Reply{Status: 200, Body: []byte("ok")})
		return true
	})
	first := "POST /x HTTP/1.1\r\nHost: x\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
	c := framingDial(t, port)
	if _, err := io.WriteString(c, first+framingConflict); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	r, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r.Body)
	_ = r.Body.Close() // 尽力清理：响应已经完整读取
	if err != nil || r.StatusCode != 200 || string(b) != "ok" {
		t.Fatalf("first: %v %q %v", r, b, err)
	}
	out, err := io.ReadAll(br)
	if err != nil || !bytes.HasPrefix(out, []byte("HTTP/1.1 400 Bad Request\r\n")) || dispatched.Load() != 1 {
		t.Fatalf("second: %q %v count=%d", out, err, dispatched.Load())
	}
}

// TestFramingObserverSequentialKeepalive 验证复用连接时标记不会串到下一请求。
func TestFramingObserverSequentialKeepalive(t *testing.T) {
	s, port := startServer(t, loadConfig(t))
	s.Handle(StageEvent, func(w http.ResponseWriter, r *Request) bool {
		s.Respond(w, r.Request, Reply{Status: 200, Body: []byte("ok")})
		return true
	})
	c := framingDial(t, port)
	br := bufio.NewReader(c)
	for range 2 {
		if _, err := io.WriteString(c, "GET /x HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		r, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r.Body)
		_ = r.Body.Close() // 尽力清理：响应已经完整读取
		if err != nil || r.StatusCode != 200 || string(b) != "ok" {
			t.Fatalf("response: %v %q %v", r, b, err)
		}
	}
	if _, err := io.WriteString(c, framingConflict); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(br)
	if err != nil || !bytes.HasPrefix(out, []byte("HTTP/1.1 400 Bad Request\r\n")) {
		t.Fatalf("last: %q %v", out, err)
	}
}

// TestFramingObserverTLS 验证 TLS 解密后识别冲突并保留请求的 TLS 状态。
func TestFramingObserverTLS(t *testing.T) {
	s, ln, cfg := framingTLSFixture(t)
	var dispatched atomic.Int32
	s.Handle(StageEvent, func(w http.ResponseWriter, r *Request) bool {
		if r.TLS == nil {
			t.Error("missing TLS state")
		}
		dispatched.Add(1)
		s.Respond(w, r.Request, Reply{Status: 200, Body: []byte("ok")})
		return true
	})
	c := framingTLSClient(t, s, ln, cfg)
	var err error
	if _, err = io.WriteString(c, "GET /x HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	r, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r.Body)
	_ = r.Body.Close() // 尽力清理：响应已经完整读取
	if err != nil || r.StatusCode != 200 || string(b) != "ok" {
		t.Fatalf("first: %v %q %v", r, b, err)
	}
	if _, err = io.WriteString(c, framingConflict); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(br)
	if err != nil || !bytes.HasPrefix(out, []byte("HTTP/1.1 400 Bad Request\r\n")) || dispatched.Load() != 1 {
		t.Fatalf("conflict: %q %v count=%d", out, err, dispatched.Load())
	}
}

// TestFramingObserverUpgradeBufferedBytes 验证升级时保留同批读取的 WebSocket 帧。
func TestFramingObserverUpgradeBufferedBytes(t *testing.T) {
	s, port := startServer(t, loadConfig(t))
	s.Handle(StageWebSocket, func(w http.ResponseWriter, r *Request) bool {
		c, ok := s.Upgrade(w, r.Request, *r.WebSocket, nil)
		if !ok {
			t.Error("upgrade failed")
			return true
		}
		defer c.Close()
		if err := c.Serve(); !errors.Is(err, wsx.ErrPeerClosed) {
			t.Errorf("关闭帧处理: %v", err)
		}
		return true
	})
	c := framingDial(t, port)
	wire := "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n"
	// 将空的掩码 CLOSE 帧与 HTTP 头部一次发送。
	if _, err := c.Write(append([]byte(wire), 0x88, 0x80, 1, 2, 3, 4)); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(c)
	if err != nil || !bytes.HasPrefix(out, []byte("HTTP/1.1 101 Switching Protocol\r\n")) || !bytes.HasSuffix(out, []byte{0x88, 0}) {
		t.Fatalf("upgrade: %q %v", out, err)
	}
}

type framingReaderConn struct {
	net.Conn
	reader *bytes.Reader
}

// Read 从内存读取固定测试数据。
func (c framingReaderConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// TestFramingObserverHeaderLimit 验证头部观察上限及超限后原样转发。
func TestFramingObserverHeaderLimit(t *testing.T) {
	wire := "GET /x HTTP/1.1\r\nHost: x\r\nX-Large: " + strings.Repeat("a", framingHeaderLimit) + "\r\n\r\n"
	c := &framingConn{Conn: framingReaderConn{reader: bytes.NewReader([]byte(wire))}}
	out, err := io.ReadAll(c)
	if err != nil || string(out) != wire || !c.failed || len(c.header) != 0 || c.take(&http.Request{}) != (framingMarker{}) {
		t.Fatalf("limit: len=%d failed=%v err=%v", len(out), c.failed, err)
	}
}

// TestFramingObserverHTTP10IgnoredTE 验证标准库在 HTTP/1.0 忽略 TE 后，观察失败不能拒绝正常请求。
func TestFramingObserverHTTP10IgnoredTE(t *testing.T) {
	s, port := startServer(t, loadConfig(t))
	var dispatched atomic.Int32
	s.Handle(StageEvent, func(w http.ResponseWriter, r *Request) bool {
		dispatched.Add(1)
		s.Respond(w, r.Request, Reply{Status: 200, Body: []byte("ok")})
		return true
	})
	c := framingDial(t, port)
	if _, err := io.WriteString(c, "POST /x HTTP/1.0\r\nTransfer-Encoding: chunked\r\nContent-Length: 3\r\n\r\nabc"); err != nil {
		t.Fatal(err)
	}
	r, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if r.StatusCode != 200 || dispatched.Load() != 1 {
		t.Fatalf("HTTP/1.0 status=%d dispatched=%d", r.StatusCode, dispatched.Load())
	}
}

// TestFramingObserverMarkerMismatch 验证标记不一致时永久停止观察，而不是将普通请求误判为冲突。
func TestFramingObserverMarkerMismatch(t *testing.T) {
	c := &framingConn{}
	c.mark(framingMarker{transfer: true, hasLength: true, length: 3})
	m := c.take(&http.Request{ContentLength: 3})
	if m != (framingMarker{}) || !c.failed || !c.bypass {
		t.Fatalf("marker=%+v failed=%v", m, c.failed)
	}
}

// framingTLSFixture 准备独立的本机 TLS 监听和 HTTP 服务。
func framingTLSFixture(t *testing.T) (*Server, net.Listener, *tls.Config) {
	t.Helper()
	// 使用 httptest 本机证书，不访问外网或生成证书文件。
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	cfg := fixture.TLS.Clone()
	fixture.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := New(loadConfig(t))
	return s, ln, cfg
}

// framingTLSClient 启动服务并建立本机测试连接，注册资源回收。
func framingTLSClient(t *testing.T, s *Server, ln net.Listener, cfg *tls.Config) *tls.Conn {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- s.Serve(tls.NewListener(ln, cfg)) }()
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("关闭测试服务: %v", err)
		}
		if err := <-done; err != nil {
			t.Errorf("测试服务退出: %v", err)
		}
	})
	c, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true}) // 仅使用本机测试证书。
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() }) // 尽力清理：测试连接已经用完
	if err = c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return c
}

// TestFramingObserverExternalHandler 验证外部标准库监听器不具有原始标记时仍安全拒绝 TE。
func TestFramingObserverExternalHandler(t *testing.T) {
	s := New(loadConfig(t))
	req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(framingConflict)))
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusNotImplemented || w.Header().Get("Connection") != "close" {
		t.Fatalf("fallback status=%d headers=%v", w.Code, w.Header())
	}
}

// TestFramingObserverTLSDisabledALPN 验证未启用的 TLS 应用层协议不会被交给 HTTP 处理器。
func TestFramingObserverTLSDisabledALPN(t *testing.T) {
	s, ln, cfg := framingTLSFixture(t)
	cfg.NextProtos = []string{"example/test"}
	done := make(chan error, 1)
	go func() { done <- s.Serve(tls.NewListener(ln, cfg)) }()
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("关闭测试服务: %v", err)
		}
		if err := <-done; err != nil {
			t.Errorf("测试服务退出: %v", err)
		}
	})
	c, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true, NextProtos: cfg.NextProtos}) // 仅使用本机测试证书。
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err = c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if c.ConnectionState().NegotiatedProtocol != "example/test" {
		t.Fatal("ALPN 未协商成功")
	}
	if _, err = c.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("未关闭禁用协议连接: %v", err)
	}
}
