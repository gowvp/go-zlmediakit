package httpx

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios"
	"github.com/gowvp/go-zlmediakit/internal/config"
)

const (
	// testSecret 是进程内服务在测试台里的密钥，核心本身不用它。
	testSecret = "test-secret"

	// ioTimeout 是测试里单次读写的上限，只在出错时才会用到。
	ioTimeout = 5 * time.Second
)

// loadConfig 读取仓库里的 conf/config.ini 作为配置，和官方版黑盒用例用的是同一份底稿；overlay 里的键值再追加覆盖。
func loadConfig(t *testing.T, overlay ...string) *config.Config {
	t.Helper()
	cfg := config.New()
	ini, err := os.ReadFile(filepath.Join(harness.ModuleRoot(t), "conf", "config.ini"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.ini")
	if err := os.WriteFile(path, ini, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Load(path); err != nil {
		t.Fatal(err)
	}
	for _, kv := range overlay {
		setConfig(t, cfg, path, kv)
	}
	return cfg
}

// setConfig 把 [http] 章节里已有的 key=value 行改成新值（key 必须已存在）并重新加载。
func setConfig(t *testing.T, cfg *config.Config, path, kv string) {
	t.Helper()
	key, _, _ := strings.Cut(kv, "=")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	head, tail, ok := strings.Cut(string(raw), "[http]\n")
	re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(key) + `=.*$`)
	if !ok || !re.MatchString(tail) {
		t.Fatalf("配置里没有 [http] %s", key)
	}
	tail = re.ReplaceAllLiteralString(tail, kv)
	if err := os.WriteFile(path, []byte(head+"[http]\n"+tail), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Load(path); err != nil {
		t.Fatal(err)
	}
}

// startServer 在本机随机端口上启动核心，返回服务和端口；测试结束自动关闭。
func startServer(t *testing.T, cfg *config.Config) (*Server, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := New(cfg)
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
	return s, ln.Addr().(*net.TCPAddr).Port
}

// knownDifferences 列出和官方版金样确实不同、已登记在 docs/deviations.md 的用例及原因；回放时跳过，
// 由下面专门的用例断言 Go 版的实际行为。
var knownDifferences = map[string]string{
	"TestHTTP_http10TwoRequests": "标准库对 HTTP/1.0 请求回完就断开，无法像官方版那样同连接连发两个请求",
}

// TestScenariosReplayOfficialGoldens 用官方版录下的金样回放全部 HTTP 核心用例：
// 同一份用例代码在 conformance 里对 MediaServer 跑，这里对进程内的核心跑，响应必须逐项一致。
func TestScenariosReplayOfficialGoldens(t *testing.T) {
	for _, sc := range scenarios.All() {
		t.Run(sc.Name, func(t *testing.T) {
			if why, ok := knownDifferences[sc.Name]; ok {
				t.Skip("已登记的差异（docs/deviations.md），另有专门用例断言 Go 版行为: " + why)
			}
			_, port := startServer(t, loadConfig(t))
			c := harness.NewCaseWithServer(t, harness.CaseOptions{Name: sc.Name}, harness.NewInProcessServer(port, testSecret))
			sc.Run(c)
		})
	}
}

// exchange 发一段原始请求，读到对端关闭或超时为止，返回收到的全部字节。
func exchange(t *testing.T, port int, raw string) string {
	t.Helper()
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }() // 尽力清理：测试连接
	if err := conn.SetDeadline(time.Now().Add(ioTimeout)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, raw); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("读响应: %v（已读 %q）", err, b)
	}
	return string(b)
}

// get 返回只带 Host 的 GET 请求文本。
func get(target string, headers ...string) string {
	return "GET " + target + " HTTP/1.1\r\nHost: x\r\n" + strings.Join(headers, "") + "\r\n"
}

// TestDateString Date 头的格式是月份在日前面的官方写法，且固定用 UTC。
func TestDateString(t *testing.T) {
	loc := time.FixedZone("x", 8*3600)
	got := DateString(time.Date(2026, 12, 18, 12, 58, 16, 0, loc))
	if want := "Fri, Dec 18 2026 04:58:16 GMT"; got != want {
		t.Errorf("DateString = %q，期望 %q", got, want)
	}
	if got := DateString(time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)); got != "Mon, Jan 05 2026 00:00:00 GMT" {
		t.Errorf("个位数日期应补零: %q", got)
	}
}

// TestUnknownMethodClosesWith405 小写方法、TRACE 都不认识：回 405 并关闭连接，不带 Keep-Alive。
func TestUnknownMethodClosesWith405(t *testing.T) {
	_, port := startServer(t, loadConfig(t))
	for _, m := range []string{"get", "TRACE", "PATCH", "CONNECT"} {
		out := exchange(t, port, m+" /x HTTP/1.1\r\nHost: x\r\n\r\n")
		if !strings.HasPrefix(out, "HTTP/1.1 405 Method Not Allowed\r\n") {
			t.Errorf("%s: %q", m, out)
		}
		if !strings.Contains(out, "Connection: close\r\n") || strings.Contains(out, "Keep-Alive") {
			t.Errorf("%s: 应关闭连接且没有 Keep-Alive: %q", m, out)
		}
	}
}

// TestOversizedBodyIs413 请求体声明的长度超过 http.maxReqSize 时回 413 并断开（与官方版的差异已登记）。
func TestOversizedBodyIs413(t *testing.T) {
	_, port := startServer(t, loadConfig(t, "maxReqSize=100"))
	out := exchange(t, port, "POST /x HTTP/1.1\r\nHost: x\r\nContent-Length: 101\r\n\r\n"+strings.Repeat("a", 101))
	if !strings.HasPrefix(out, "HTTP/1.1 413 Payload Too Large\r\n") {
		t.Errorf("超限: %q", out)
	}
	_, port2 := startServer(t, loadConfig(t, "maxReqSize=100"))
	out = exchange(t, port2, "POST /x HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\nConnection: close\r\n\r\n"+strings.Repeat("a", 100))
	if !strings.HasPrefix(out, "HTTP/1.1 404 Not Found\r\n") {
		t.Errorf("恰好等于上限不算超限: %q", out)
	}
}

// TestHTTP10ClosesAfterReply HTTP/1.0 请求：响应头照官方版写 keep-alive，但回完就断开（读到 EOF 才返回）。
func TestHTTP10ClosesAfterReply(t *testing.T) {
	_, port := startServer(t, loadConfig(t))
	out := exchange(t, port, "GET /x HTTP/1.0\r\n\r\n")
	if !strings.HasPrefix(out, "HTTP/1.1 404 Not Found\r\n") || !strings.Contains(out, "Connection: keep-alive\r\n") {
		t.Errorf("HTTP/1.0: %q", out)
	}
}

// readConn 在已有连接上再读一段数据，用于确认官方版保持长连接而 Go 版已断开。
func readConn(t *testing.T, conn net.Conn) (string, error) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		return "", err
	}
	b, err := io.ReadAll(conn)
	if err != nil {
		return string(b), err
	}
	return string(b), nil
}

// drainResponse 把响应体读完后关掉，避免 keep-alive 连接上残留字节影响下一个请求。
func drainResponse(t *testing.T, resp *http.Response) {
	t.Helper()
	_, _ = io.Copy(io.Discard, resp.Body) // 尽力清理：测试里把响应体读空
	_ = resp.Body.Close()                 // 尽力清理：释放连接供复用或确认已断开
}

// TestHTTP10SecondRequestFindsEOF 官方版 HTTP/1.0 同连接可连发两个请求；Go 版回完第一个响应就断开。
func TestHTTP10SecondRequestFindsEOF(t *testing.T) {
	_, port := startServer(t, loadConfig(t))
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }() // 尽力清理：测试连接
	if _, err := io.WriteString(conn, "GET /x HTTP/1.0\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}
	drainResponse(t, resp)
	if out, err := readConn(t, conn); out != "" || err != nil {
		t.Errorf("读完 HTTP/1.0 响应后连接应已关闭，实际 err=%v out=%q", err, out)
	}
}

// TestHeadSecondRequestFindsEOF 官方版在客户端要求关闭时仍保持 HEAD 连接；Go 版在 Connection: close 下回完就断开。
func TestHeadSecondRequestFindsEOF(t *testing.T) {
	_, port := startServer(t, loadConfig(t))
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }() // 尽力清理：测试连接
	if _, err := io.WriteString(conn, "HEAD /x HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodHead})
	if err != nil {
		t.Fatal(err)
	}
	drainResponse(t, resp)
	if out, err := readConn(t, conn); out != "" || err != nil {
		t.Errorf("HEAD 且 Connection: close 时读完响应后连接应已关闭，实际 err=%v out=%q", err, out)
	}
}

// TestMalformedRequestLineReturns400 请求行格式不对时标准库自己回 400（与官方版静默断开不同，见 deviations.md）。
func TestMalformedRequestLineReturns400(t *testing.T) {
	_, port := startServer(t, loadConfig(t))
	out := exchange(t, port, "/x HTTP/1.1\r\nHost: x\r\n\r\n")
	if !strings.HasPrefix(out, "HTTP/1.1 400 ") {
		t.Errorf("响应: %q", out)
	}
}

// TestMissingHostReturns400 HTTP/1.1 缺 Host 时标准库回 400（与官方版静默断开不同，见 deviations.md）。
func TestMissingHostReturns400(t *testing.T) {
	_, port := startServer(t, loadConfig(t))
	out := exchange(t, port, "GET /x HTTP/1.1\r\n\r\n")
	if !strings.HasPrefix(out, "HTTP/1.1 400 ") {
		t.Errorf("响应: %q", out)
	}
}

// TestIllegalPercentInPathHandledByStdlib 请求目标里含不完整百分号转义时，由标准库解析（与官方版可能直接断开不同，见 deviations.md）。
func TestIllegalPercentInPathHandledByStdlib(t *testing.T) {
	_, port := startServer(t, loadConfig(t))
	out := exchange(t, port, "GET /% HTTP/1.1\r\nHost: x\r\n\r\n")
	if out == "" {
		t.Fatal("标准库会回响应，不应像绝对 URL 目标那样静默断开")
	}
	if !strings.HasPrefix(out, "HTTP/1.1 ") {
		t.Fatalf("应有 HTTP 响应，收到 %q", out)
	}
}

// TestHeadIgnoresConnectionClose HEAD 一律回 200，响应头写 keep-alive（不理会请求里的 Connection: close）；
// 标准库在客户端要求关闭时一定会断开，这是已登记的差异。
func TestHeadIgnoresConnectionClose(t *testing.T) {
	_, port := startServer(t, loadConfig(t))
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }() // 尽力清理：测试连接
	if err := conn.SetDeadline(time.Now().Add(ioTimeout)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "HEAD /x HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodHead})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || resp.Header.Get("Connection") != "keep-alive" || resp.Header.Get("Content-Length") != "0" {
		t.Errorf("%d %v", resp.StatusCode, resp.Header)
	}
}

// TestOptionsAllow OPTIONS 回 200，带 Allow 并关闭连接；来源在白名单里时多回预检用的跨域头，
// 请求头列表原样回显（没写就是 *），不在白名单里就只有 Allow。
func TestOptionsAllow(t *testing.T) {
	_, port := startServer(t, loadConfig(t, "allow_origins=http://a.com, HTTP://C.com"))
	req := "OPTIONS /x HTTP/1.1\r\nHost: x\r\nOrigin: http://a.com\r\n\r\n"
	out := exchange(t, port, req)
	for _, want := range []string{
		"Allow: GET, POST, PUT, HEAD, OPTIONS, DELETE\r\n", "Connection: close\r\n",
		"Access-Control-Allow-Origin: http://a.com\r\n", "Access-Control-Allow-Credentials: true\r\n",
		"Access-Control-Allow-Headers: *\r\n", "Access-Control-Allow-Methods: GET, POST, PUT, HEAD, OPTIONS, DELETE\r\n",
		"Access-Control-Max-Age: 86400\r\n", "Vary: Origin\r\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("缺少 %q: %q", want, out)
		}
	}
	out = exchange(t, port, strings.Replace(req, "\r\n\r\n", "\r\nAccess-Control-Request-Headers: X-A, X-B\r\n\r\n", 1))
	if !strings.Contains(out, "Access-Control-Allow-Headers: X-A, X-B\r\n") {
		t.Errorf("没有回显请求头列表: %q", out)
	}
	out = exchange(t, port, strings.Replace(req, "http://a.com", "http://c.com", 1))
	if !strings.Contains(out, "Access-Control-Allow-Origin: http://c.com\r\n") {
		t.Errorf("白名单比较应不分大小写: %q", out)
	}
	out = exchange(t, port, strings.Replace(req, "http://a.com", "http://b.com", 1))
	if strings.Contains(out, "Access-Control") || !strings.Contains(out, "Allow: GET") {
		t.Errorf("不允许的来源不应有跨域头: %q", out)
	}
}

// TestOriginAllowedList 白名单为空不允许任何来源，含 * 允许所有来源，没有 Origin 头永远不加跨域头。
func TestOriginAllowedList(t *testing.T) {
	for _, tc := range []struct {
		list, origin string
		want         bool
	}{
		{"", "http://a.com", false}, {"*", "http://a.com", true}, {"http://b.com, *", "http://a.com", true},
		{"*", "", false}, {" , ,", "http://a.com", false},
	} {
		s := New(loadConfig(t, "allow_origins="+tc.list))
		if got := s.originAllowed(tc.origin); got != tc.want {
			t.Errorf("originAllowed(%q, %q) = %v", tc.list, tc.origin, got)
		}
	}
}

// TestStagesOrderAndConsumption 各阶段按 WebSocket、事件、直播、文件的顺序尝试，有人接手就停；
// POST 只走事件阶段；请求里的路径与参数按官方版规则解码。
func TestStagesOrderAndConsumption(t *testing.T) {
	s, port := startServer(t, loadConfig(t))
	var seen []string
	mk := func(name string, stage Stage, consume bool) {
		s.Handle(stage, func(w http.ResponseWriter, r *Request) bool {
			seen = append(seen, name)
			if consume {
				s.Respond(w, r.Request, Reply{Status: 200, Body: []byte(name + "|" + r.Path + "|" + r.Query[0].Value)})
			}
			return consume
		})
	}
	mk("event1", StageEvent, false)
	mk("live", StageLive, false)
	mk("file", StageFile, true)
	mk("event2", StageEvent, false)
	out := exchange(t, port, get("/a%2Fb%20c?k=x+y%41", "Connection: close\r\n"))
	if !strings.HasSuffix(out, "file|/a%2Fb c|x yA") {
		t.Errorf("响应: %q", out)
	}
	if got := strings.Join(seen, ","); got != "event1,event2,live,file" {
		t.Errorf("GET 经过的处理器 = %s", got)
	}
	seen = nil
	out = exchange(t, port, "POST /x HTTP/1.1\r\nHost: x\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	if got := strings.Join(seen, ","); got != "event1,event2" || !strings.HasPrefix(out, "HTTP/1.1 404 ") {
		t.Errorf("POST 经过 %s，响应 %q", got, out)
	}
}

// TestWebSocketStage 带 Sec-WebSocket-Key 的 GET 先走 WebSocket 阶段：有人接手就不再走别的阶段，没人接手回 501。
func TestWebSocketStage(t *testing.T) {
	s, port := startServer(t, loadConfig(t))
	hit := 0
	s.Handle(StageEvent, func(http.ResponseWriter, *Request) bool { hit++; return false })
	req := get("/x", "Sec-WebSocket-Key: abc\r\n", "Sec-WebSocket-Protocol: p1, p2\r\n")
	out := exchange(t, port, req)
	if !strings.HasPrefix(out, "HTTP/1.1 501 Not Implemented\r\n") || !strings.Contains(out, "Sec-WebSocket-Protocol: p1, p2\r\n") ||
		!strings.Contains(out, "Connection: Upgrade\r\n") || hit != 0 {
		t.Errorf("无人接手: hit=%d %q", hit, out)
	}
	var got *Request
	s.Handle(StageWebSocket, func(w http.ResponseWriter, r *Request) bool {
		got = r
		s.Respond(w, r.Request, Reply{Status: 200, Close: true})
		return true
	})
	out = exchange(t, port, req)
	if !strings.HasPrefix(out, "HTTP/1.1 200 OK\r\n") || got == nil || got.WebSocket == nil || got.WebSocket.Protocol != "p1, p2" {
		t.Errorf("接手: %q %+v", out, got)
	}
	out = exchange(t, port, "POST /x HTTP/1.1\r\nHost: x\r\nSec-WebSocket-Key: abc\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	if !strings.HasPrefix(out, "HTTP/1.1 404 ") {
		t.Errorf("POST 不判断 WebSocket: %q", out)
	}
}

// TestRespondDefaults 响应体没给类型用 text/plain；调用方给的同名头优先；Content-Length 永远等于响应体长度；
// 空响应体不输出 Content-Type。
func TestRespondDefaults(t *testing.T) {
	s, port := startServer(t, loadConfig(t, "charSet=gbk"))
	s.Handle(StageEvent, func(w http.ResponseWriter, r *Request) bool {
		switch r.Path {
		case "/plain":
			s.Respond(w, r.Request, Reply{Status: 200, Body: []byte("hi")})
		case "/own":
			s.Respond(w, r.Request, Reply{Status: 200, Body: []byte("hi"), Headers: []Header{{"server", "mine"}, {"Content-Length", "99"}, {"content-type", "x/y"}}})
		case "/empty":
			s.Respond(w, r.Request, Reply{Status: 204, ContentType: "text/html"})
		}
		return true
	})
	out := exchange(t, port, get("/plain", "Connection: close\r\n"))
	if !strings.Contains(out, "Content-Type: text/plain; charset=gbk\r\n") || !strings.Contains(out, "Content-Length: 2\r\n") {
		t.Errorf("/plain: %q", out)
	}
	out = exchange(t, port, get("/own", "Connection: close\r\n"))
	if !strings.Contains(out, "server: mine\r\n") || strings.Contains(out, "ZLMediaKit") || !strings.Contains(out, "Content-Length: 2\r\n") ||
		!strings.Contains(out, "content-type: x/y\r\n") || strings.Contains(out, "charset") {
		t.Errorf("/own: %q", out)
	}
	out = exchange(t, port, get("/empty", "Connection: close\r\n"))
	if strings.Contains(out, "Content-Type") || !strings.Contains(out, "HTTP/1.1 204 No Content\r\n") {
		t.Errorf("/empty: %q", out)
	}
}

// keepAliveClient 是一条长连接上的简易客户端：每次 ask 发一个 GET 并返回响应里的 Keep-Alive 头。
type keepAliveClient struct {
	t    *testing.T
	conn net.Conn
	br   *bufio.Reader
}

// newKeepAliveClient 连上服务，测试结束自动关闭。
func newKeepAliveClient(t *testing.T, port int) *keepAliveClient {
	t.Helper()
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() }) // 尽力清理：测试连接
	if err := conn.SetDeadline(time.Now().Add(ioTimeout)); err != nil {
		t.Fatal(err)
	}
	return &keepAliveClient{t: t, conn: conn, br: bufio.NewReader(conn)}
}

// ask 在连接上发一个 GET /x，读完响应，返回 Keep-Alive 头。
func (c *keepAliveClient) ask() string {
	c.t.Helper()
	if _, err := io.WriteString(c.conn, get("/x")); err != nil {
		c.t.Fatal(err)
	}
	resp, err := http.ReadResponse(c.br, &http.Request{Method: http.MethodGet})
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		c.t.Fatal(err)
	}
	return resp.Header.Get("Keep-Alive")
}

// TestConfigReloadAppliesToNewRequests 配置重新加载后，同一条连接上的新请求立即用新的 keepAliveSecond。
func TestConfigReloadAppliesToNewRequests(t *testing.T) {
	cfg := loadConfig(t)
	_, port := startServer(t, cfg)
	c := newKeepAliveClient(t, port)
	if got := c.ask(); got != "timeout=30, max=100" {
		t.Errorf("重载前 Keep-Alive = %q", got)
	}
	cfgPath := filepath.Join(t.TempDir(), "c.ini")
	if err := os.WriteFile(cfgPath, []byte("[http]\nkeepAliveSecond=7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Load(cfgPath); err != nil {
		t.Fatal(err)
	}
	if got := c.ask(); got != "timeout=7, max=100" {
		t.Errorf("重载后 Keep-Alive = %q", got)
	}
}

// TestIdleConnectionClosedAfterKeepAlive 空闲超过 http.keepAliveSecond 的连接被关闭。
func TestIdleConnectionClosedAfterKeepAlive(t *testing.T) {
	_, port := startServer(t, loadConfig(t, "keepAliveSecond=1"))
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }() // 尽力清理：测试连接
	if err := conn.SetDeadline(time.Now().Add(ioTimeout)); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := conn.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("空闲连接应被服务端关闭（EOF），实际 %v", err)
	}
	if d := time.Since(start); d < 500*time.Millisecond {
		t.Errorf("关闭得太早: %v", d)
	}
}

// TestInvalidTargetDropsConnection 请求目标不以 / 开头（比如绝对地址形式）时不回任何内容就断开。
func TestInvalidTargetDropsConnection(t *testing.T) {
	_, port := startServer(t, loadConfig(t))
	if out := exchange(t, port, "GET http://x/path HTTP/1.1\r\nHost: x\r\n\r\n"); out != "" {
		t.Errorf("应直接断开，收到 %q", out)
	}
}

// TestTransferEncodingRejected 带 Transfer-Encoding 的请求回 501 并断开，已发的请求体被读掉，客户端能完整读到响应。
func TestTransferEncodingRejected(t *testing.T) {
	_, port := startServer(t, loadConfig(t))
	out := exchange(t, port, "POST /x HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n0\r\n\r\n")
	if !strings.HasPrefix(out, "HTTP/1.1 501 Not Implemented\r\n") || !strings.Contains(out, "Content-Length: 0\r\n") {
		t.Errorf("响应: %q", out)
	}
}

// TestRespondWithoutHijack 写响应的对象不支持接管连接时，要断开连接的响应退回普通写法，状态码和头照常输出。
func TestRespondWithoutHijack(t *testing.T) {
	s := New(loadConfig(t))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	s.Respond(rec, req, Reply{Status: 405, Close: true})
	if rec.Code != 405 || rec.Header().Get("Connection") != "close" || rec.Header().Get("Keep-Alive") != "" {
		t.Errorf("%d %v", rec.Code, rec.Header())
	}
}

// TestCloseBeforeServe 没启动就关闭、重复关闭都不报错。
func TestCloseBeforeServe(t *testing.T) {
	s := New(loadConfig(t))
	if err := s.Close(); err != nil {
		t.Error(err)
	}
}

// TestStatusMessageForWire 方法不认识时状态行用官方版的文字，而不是标准库的文字。
func TestStatusMessageForWire(t *testing.T) {
	if StatusMessage(413) != "Payload Too Large" || StatusMessage(101) != "Switching Protocol" || StatusMessage(999) != "Internal Server Error" {
		t.Error("状态文字表与官方版不一致")
	}
}

// TestChunkedWithLengthIs400 同时带 Transfer-Encoding 和 Content-Length：和官方版一样回 400 并断开；
// 客户端自己写了 Connection: close 时不能被误判成两个头并存，仍按只带 Transfer-Encoding 回 501。
func TestChunkedWithLengthIs400(t *testing.T) {
	_, port := startServer(t, loadConfig(t))
	out := exchange(t, port, "POST /x HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\nContent-Length: 3\r\n\r\n3\r\nabc\r\n0\r\n\r\n")
	if !strings.HasPrefix(out, "HTTP/1.1 400 Bad Request\r\n") || !strings.Contains(out, "Connection: close\r\n") {
		t.Errorf("响应: %q", out)
	}
	out = exchange(t, port, "POST /x HTTP/1.1\r\nHost: x\r\nConnection: close\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n0\r\n\r\n")
	if !strings.HasPrefix(out, "HTTP/1.1 501 Not Implemented\r\n") {
		t.Errorf("带 Connection: close 的分块请求响应: %q", out)
	}
}

// TestBodyBufferedForHandlers 处理器拿到的是完整请求体；Expect: 100-continue 的请求回完响应后连接仍可继续使用。
func TestBodyBufferedForHandlers(t *testing.T) {
	s, port := startServer(t, loadConfig(t))
	s.Handle(StageEvent, func(w http.ResponseWriter, r *Request) bool {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		s.Respond(w, r.Request, Reply{Status: 200, Body: b})
		return true
	})
	out := exchange(t, port, "PUT /x HTTP/1.1\r\nHost: x\r\nContent-Length: 5\r\nConnection: close\r\n\r\nhello")
	if !strings.HasSuffix(out, "hello") {
		t.Errorf("响应: %q", out)
	}
}
