package harness

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

// logRecorder 收集 Hook 接收器打出的日志，供断言“记了什么”。
type logRecorder struct {
	mu    sync.Mutex
	lines []string
}

// logf 满足 HookServer 的日志函数签名，把格式化后的文本存起来。
func (l *logRecorder) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

// all 返回目前记下的全部日志行。
func (l *logRecorder) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

// dialHook 连到 Hook 接收器，返回可连发请求的原始连接。
func dialHook(t *testing.T, h *HookServer) *HTTPConn {
	t.Helper()
	return mustDial(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(h.Port())), 2*time.Second)
}

// hookPost 构造一个发给 Hook 路径的 POST 请求。
func hookPost(path, body string) Request {
	return Request{Method: "POST", Target: path, Headers: []Header{{"Host", "hook"}, {"Content-Length", strconv.Itoa(len(body))}}, Body: []byte(body)}
}

// TestHookServer_keepAliveRecordsInOrder 有脚本且不要求关闭时连接保持，同一连接连发三个请求按到达顺序记录。
func TestHookServer_keepAliveRecordsInOrder(t *testing.T) {
	h := StartHookServer(t)
	h.SetHandler("/index/hook/on_a", HookHandler{})
	conn := dialHook(t, h)
	for i := 1; i <= 3; i++ {
		resp, err := conn.RoundTrip(hookPost("/index/hook/on_a?i="+strconv.Itoa(i), "n"+strconv.Itoa(i)))
		if err != nil || resp.Status != 200 {
			t.Fatalf("第 %d 个请求: 状态 %d, 错误 %v", i, resp.Status, err)
		}
	}
	recs := h.Records()
	if len(recs) != 3 {
		t.Fatalf("记录条数 = %d", len(recs))
	}
	for i, r := range recs {
		want := fmt.Sprintf("POST /index/hook/on_a?i=%d n%d", i+1, i+1)
		if got := fmt.Sprintf("%s %s %s", r.Method, r.Target, r.Body); got != want {
			t.Errorf("第 %d 条 = %q, 期望 %q", i+1, got, want)
		}
	}
}

// readExactly 从连接读取恰好 n 个字节。
func readExactly(t *testing.T, c net.Conn, n int) string {
	t.Helper()
	buf := make([]byte, n)
	if err := c.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("读应答: %v", err)
	}
	return string(buf)
}

// dialPlain 拨一条普通 TCP 连接到 Hook 接收器，用来逐字节检查应答。
func dialPlain(t *testing.T, h *HookServer) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(h.Port())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close() // 尽力清理：测试结束关闭连接
	})
	return c
}

// expectClosed 断言对端已经关闭连接（读到 EOF）。
func expectClosed(t *testing.T, c net.Conn) {
	t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("期望对端关闭连接，实际读到 %d 字节, 错误 %v", n, err)
	}
}

// TestHookServer_defaultReplyClosesConnection 没有脚本时应答是固定的 JSON 成功体并带 Connection: close，写完就关闭连接。
func TestHookServer_defaultReplyClosesConnection(t *testing.T) {
	h := StartHookServer(t)
	c := dialPlain(t, h)
	if _, err := io.WriteString(c, "POST /index/hook/on_x HTTP/1.1\r\nHost: h\r\nContent-Length: 0\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	want := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: 26\r\n\r\n" + `{"code":0,"msg":"success"}`
	if got := readExactly(t, c, len(want)); got != want {
		t.Fatalf("应答 = %q\n期望 %q", got, want)
	}
	expectClosed(t, c)
}

// TestHookServer_scriptedReplyBytes 脚本应答的状态码、头、体、原因短语逐字节符合；没写 Connection 就补 keep-alive 并保持连接。
func TestHookServer_scriptedReplyBytes(t *testing.T) {
	h := StartHookServer(t)
	h.SetHandler("/index/hook/on_t", HookHandler{StatusCode: 418, Headers: []Header{{"X-Hook", "1"}}, Body: []byte("tea!")})
	c := dialPlain(t, h)
	for range 2 {
		if _, err := io.WriteString(c, "POST /index/hook/on_t?a=1 HTTP/1.1\r\nHost: h\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		want := "HTTP/1.1 418 I'm a teapot\r\nX-Hook: 1\r\nContent-Length: 4\r\nConnection: keep-alive\r\n\r\ntea!"
		if got := readExactly(t, c, len(want)); got != want {
			t.Fatalf("应答 = %q\n期望 %q", got, want)
		}
	}
}

// TestHookServer_scriptedCloseHeader 脚本应答里带 Connection: close 时写完就关闭连接。
func TestHookServer_scriptedCloseHeader(t *testing.T) {
	h := StartHookServer(t)
	h.SetHandler("/index/hook/on_c", HookHandler{StatusCode: 500, Headers: []Header{{"Connection", "Close"}}})
	c := dialPlain(t, h)
	if _, err := io.WriteString(c, "GET /index/hook/on_c HTTP/1.1\r\nHost: h\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	want := "HTTP/1.1 500 Internal Server Error\r\nConnection: Close\r\nContent-Length: 0\r\n\r\n"
	if got := readExactly(t, c, len(want)); got != want {
		t.Fatalf("应答 = %q\n期望 %q", got, want)
	}
	expectClosed(t, c)
}

// TestHookServer_chunkedRequestBody 请求体是 chunked 时按解码后的内容记录，头保持原样。
func TestHookServer_chunkedRequestBody(t *testing.T) {
	h := StartHookServer(t)
	c := dialPlain(t, h)
	if _, err := io.WriteString(c, "POST /index/hook/on_k HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n2\r\nde\r\n0\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.WaitFor("/index/hook/on_k", 1, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	rec := h.Records()[0]
	if string(rec.Body) != "abcde" || len(rec.Headers) != 1 || rec.Headers[0] != (Header{"Transfer-Encoding", "chunked"}) {
		t.Errorf("记录 = %+v", rec)
	}
}

// TestHookServer_rejectsBadRequests 畸形请求、非法 Content-Length、超限的请求体：关闭连接、不留记录、记一条日志。
func TestHookServer_rejectsBadRequests(t *testing.T) {
	cases := []struct{ name, raw, wantLog string }{
		{"请求行畸形", "GARBAGE\r\n\r\n", `Hook 接收器读请求失败，关闭连接: 请求行畸形: "GARBAGE"`},
		{"Content-Length 非法", "POST /x HTTP/1.1\r\nContent-Length: abc\r\n\r\n", `Hook 接收器读请求失败，关闭连接: Content-Length 非法: "abc"（含非数字字符）`},
		{"请求体超限", "POST /x HTTP/1.1\r\nContent-Length: 4194305\r\n\r\n", "Hook 接收器读请求失败，关闭连接: 请求体 4194305 字节超过上限 4194304 字节"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var logs logRecorder
			h := startHookServer(t, time.Second, logs.logf)
			conn := dialPlain(t, h)
			if _, err := io.WriteString(conn, c.raw); err != nil {
				t.Fatal(err)
			}
			expectClosed(t, conn)
			if recs := h.Records(); len(recs) != 0 {
				t.Errorf("畸形请求不应留下记录: %+v", recs)
			}
			if got := logs.all(); len(got) != 1 || got[0] != c.wantLog {
				t.Errorf("日志 = %q\n期望 [%q]", got, c.wantLog)
			}
		})
	}
}

// TestHookServer_idleTimeoutClosesQuietly 连接空闲超过超时时间就被关闭，这是预期情况，不记日志。
func TestHookServer_idleTimeoutClosesQuietly(t *testing.T) {
	var logs logRecorder
	h := startHookServer(t, 100*time.Millisecond, logs.logf)
	conn := dialPlain(t, h)
	expectClosed(t, conn)
	if got := logs.all(); len(got) != 0 {
		t.Errorf("空闲超时不应记日志: %q", got)
	}
}

// TestHookServer_peerCloseIsQuiet 对端发完请求后正常关闭连接（服务端读到 EOF）是预期情况，不记日志。
// 客户端半关闭后等服务端也关闭连接，那一刻服务端对这次读失败的处理（记不记日志）已经做完。
func TestHookServer_peerCloseIsQuiet(t *testing.T) {
	var logs logRecorder
	h := startHookServer(t, time.Second, logs.logf)
	h.SetHandler("/index/hook/on_x", HookHandler{})
	conn := dialHook(t, h)
	if _, err := conn.RoundTrip(hookPost("/index/hook/on_x", "a")); err != nil {
		t.Fatal(err)
	}
	tcp, ok := conn.conn.(*net.TCPConn)
	if !ok {
		t.Fatalf("不是 TCP 连接: %T", conn.conn)
	}
	if err := tcp.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	expectClosed(t, conn.conn)
	if got := logs.all(); len(got) != 0 {
		t.Errorf("对端正常关闭不应记日志: %q", got)
	}
	if recs := h.Records(); len(recs) != 1 {
		t.Errorf("应记录到 1 条请求: %+v", recs)
	}
}

// TestHookListenAddr 官方版要让 Docker 容器访问，监听所有网卡；Go 版只监听回环地址。
func TestHookListenAddr(t *testing.T) {
	if got := hookListenAddr(TargetOracle); got != "0.0.0.0:0" {
		t.Errorf("官方版监听地址 = %q", got)
	}
	if got := hookListenAddr(TargetGo); got != "127.0.0.1:0" {
		t.Errorf("Go 版监听地址 = %q", got)
	}
}

// TestStartHookServer_bindsByTarget 接收器按 ZLM_TARGET 绑定地址：官方版绑通配地址，Go 版只绑 127.0.0.1；
// Go 版绑在回环地址上时，同一个端口号不能再被本机上别的回环监听占用（否则连到它的请求会被别人截走）。
func TestStartHookServer_bindsByTarget(t *testing.T) {
	cases := []struct {
		target   string
		loopback bool
	}{
		{"", true},
		{"go", true},
		{"oracle", false},
	}
	for _, c := range cases {
		t.Run("ZLM_TARGET="+c.target, func(t *testing.T) {
			t.Setenv("ZLM_TARGET", c.target)
			h := StartHookServer(t)
			host, _, err := net.SplitHostPort(h.listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			if c.loopback != (host == "127.0.0.1") || c.loopback == net.ParseIP(host).IsUnspecified() {
				t.Fatalf("监听主机 = %q，期望回环地址=%v", host, c.loopback)
			}
			if !c.loopback {
				return
			}
			dup, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(h.Port())))
			if err == nil {
				_ = dup.Close() // 尽力清理：本不该成功的重复监听
				t.Fatalf("回环地址上的 %d 端口不该能被再次监听", h.Port())
			}
		})
	}
}

// failingListener 的 Accept 总是返回指定错误，用来检验接受循环对不同错误的处理。
type failingListener struct{ err error }

// Accept 直接返回预设的错误。
func (l failingListener) Accept() (net.Conn, error) { return nil, l.err }

// Close 什么也不做。
func (l failingListener) Close() error { return nil }

// Addr 返回一个空地址，接受循环不会用到它。
func (l failingListener) Addr() net.Addr { return &net.TCPAddr{} }

// TestHookServer_acceptLoopLogging 监听器被正常关闭时接受循环安静退出；其他接受错误记一条日志后退出。
func TestHookServer_acceptLoopLogging(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want []string
	}{
		{"监听器已关闭", net.ErrClosed, nil},
		{"其他错误", errors.New("boom"), []string{"Hook 接收器停止接受连接: boom"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var logs logRecorder
			h := &HookServer{listener: failingListener{err: c.err}, logf: logs.logf}
			h.acceptLoop()
			if got := logs.all(); !slices.Equal(got, c.want) {
				t.Fatalf("日志 = %q，期望 %q", got, c.want)
			}
		})
	}
}

// TestHookServer_replyWriteFailure 应答写不出去（对端已经关闭）时返回错误，并且不再保持连接。
func TestHookServer_replyWriteFailure(t *testing.T) {
	h := &HookServer{handlers: map[string]HookHandler{}}
	client, server := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close() // 尽力清理：测试结束关闭管道
	})
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	keep, err := h.reply(server, "/index/hook/on_x")
	if err == nil || keep {
		t.Fatalf("keep=%v err=%v，期望写失败且不保持连接", keep, err)
	}
}

// TestHookServer_concurrentConnections 五条连接并发各发两个请求，全部被记录且互不串扰。
func TestHookServer_concurrentConnections(t *testing.T) {
	h := StartHookServer(t)
	h.SetHandler("/index/hook/on_p", HookHandler{})
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Go(func() {
			conn, err := dialHTTPConn(net.JoinHostPort("127.0.0.1", strconv.Itoa(h.Port())), 2*time.Second)
			if err != nil {
				t.Errorf("连接 %d 拨号: %v", i, err)
				return
			}
			defer func() {
				_ = conn.Close() // 尽力清理：并发用例的连接
			}()
			for j := range 2 {
				if _, err := conn.RoundTrip(hookPost("/index/hook/on_p", fmt.Sprintf("c%d-%d", i, j))); err != nil {
					t.Errorf("连接 %d 第 %d 个请求: %v", i, j, err)
				}
			}
		})
	}
	wg.Wait()
	got := map[string]bool{}
	for _, r := range h.Records() {
		got[string(r.Body)] = true
	}
	if len(got) != 10 {
		t.Fatalf("记录到 %d 种不同的体, 期望 10: %v", len(got), got)
	}
}

// TestHookServer_portAndBaseURL Port 大于 0，BaseURL 带同一个端口和 /index/hook 前缀。
func TestHookServer_portAndBaseURL(t *testing.T) {
	h := StartHookServer(t)
	u, err := url.Parse(h.BaseURL())
	if err != nil || h.Port() <= 0 || u.Port() != strconv.Itoa(h.Port()) || u.Path != "/index/hook" {
		t.Fatalf("BaseURL=%q Port=%d 错误 %v", h.BaseURL(), h.Port(), err)
	}
}

// TestHookServer_waitFor 等待在到达时被唤醒，已到达的立即返回，超时错误说明已收到的情况。
func TestHookServer_waitFor(t *testing.T) {
	h := StartHookServer(t)
	h.SetHandler("/index/hook/on_a", HookHandler{})
	h.SetHandler("/index/hook/on_b", HookHandler{})
	conn := dialHook(t, h)
	if _, err := conn.RoundTrip(hookPost("/index/hook/on_a", "1")); err != nil {
		t.Fatal(err)
	}
	if got, err := h.WaitFor("/index/hook/on_a", 1, time.Second); err != nil || len(got) != 1 {
		t.Fatalf("已到达的应立即返回: %v, %v", got, err)
	}
	woke := make(chan []HookCall, 1)
	go func() {
		got, err := h.WaitFor("/index/hook/on_b", 1, 5*time.Second)
		if err != nil {
			t.Errorf("等待 on_b: %v", err)
		}
		woke <- got
	}()
	if _, err := conn.RoundTrip(hookPost("/index/hook/on_b", "2")); err != nil {
		t.Fatal(err)
	}
	if got := <-woke; len(got) != 1 || string(got[0].Body) != "2" {
		t.Errorf("被唤醒后得到 %+v", got)
	}
	_, err := h.WaitFor("/index/hook/on_b", 2, 50*time.Millisecond)
	want := "等待 Hook /index/hook/on_b 第 2 次超时（50ms），已收到该路径 1 次，全部 Hook 路径依次为 [/index/hook/on_a /index/hook/on_b]"
	if err == nil || err.Error() != want {
		t.Errorf("超时错误 = %v\n期望 %s", err, want)
	}
}

// TestHookCall_path Path 去掉查询串，没有查询串时原样返回。
func TestHookCall_path(t *testing.T) {
	for in, want := range map[string]string{"/a/b?x=1&y=2": "/a/b", "/a/b": "/a/b", "": "", "/a?": "/a"} {
		if got := (HookCall{Target: in}).Path(); got != want {
			t.Errorf("Path(%q) = %q, 期望 %q", in, got, want)
		}
	}
}

// TestHookServer_replyDelay 脚本里设置了 Delay，应答要等到这么久之后才出现；没设置的路径仍然立即应答。
func TestHookServer_replyDelay(t *testing.T) {
	const delay = 300 * time.Millisecond
	h := StartHookServer(t)
	h.SetHandler("/index/hook/on_slow", HookHandler{Delay: delay, Body: []byte("ok")})
	c := dialPlain(t, h)
	start := time.Now()
	if _, err := io.WriteString(c, "GET /index/hook/on_slow HTTP/1.1\r\nHost: h\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	want := "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: keep-alive\r\n\r\nok"
	if got := readExactly(t, c, len(want)); got != want {
		t.Fatalf("应答 = %q\n期望 %q", got, want)
	}
	if took := time.Since(start); took < delay {
		t.Fatalf("应答在 %v 就到了，应该至少等 %v", took, delay)
	}
}

// TestHookServer_closeDuringDelay 接收器在应答延迟期间被关闭时，延迟立刻结束，不会让处理协程一直睡到延迟届满。
func TestHookServer_closeDuringDelay(t *testing.T) {
	h := &HookServer{closed: make(chan struct{})}
	done := make(chan bool)
	go func() { done <- h.waitOrClosed(time.Minute) }()
	close(h.closed)
	select {
	case ok := <-done:
		if ok {
			t.Fatal("接收器关闭后 waitOrClosed 应返回 false")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("接收器关闭后 waitOrClosed 没有及时返回")
	}
}
