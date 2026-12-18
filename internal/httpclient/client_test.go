package httpclient

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/version"
)

// rawServer 是一个手写的 TCP 服务端：每条连接按脚本逐个应答，并把收到的原始请求头文本记下来。
type rawServer struct {
	ln   net.Listener
	mu   sync.Mutex
	reqs []string // 每条请求的请求行加头，不含空行
	body [][]byte
	conn int
}

// startRaw 启动 rawServer，reply 根据第几个请求和请求内容返回要写回的原始字节；返回 nil 表示不应答，直接挂住。
func startRaw(t *testing.T, reply func(n int, head string) []byte) *rawServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &rawServer{ln: ln}
	t.Cleanup(func() {
		if err := ln.Close(); err != nil {
			t.Errorf("关闭监听: %v", err)
		}
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conn++
			s.mu.Unlock()
			go s.serve(c, reply)
		}
	}()
	return s
}

// readRequest 读一个完整请求，返回请求头文本和请求体；连接断了返回 false。
func readRequest(br *bufio.Reader) (string, []byte, bool) {
	var head strings.Builder
	clen := 0
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return "", nil, false
		}
		if line == "\r\n" {
			break
		}
		head.WriteString(strings.TrimRight(line, "\r\n") + "\n")
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(k, "Content-Length") {
			fmt.Sscanf(strings.TrimSpace(v), "%d", &clen) // 请求头里的数字由测试自己写，格式必然正确
		}
	}
	body := make([]byte, clen)
	if _, err := io.ReadFull(br, body); err != nil {
		return "", nil, false
	}
	return head.String(), body, true
}

// serve 处理一条连接上的所有请求。
func (s *rawServer) serve(c net.Conn, reply func(n int, head string) []byte) {
	defer c.Close() // 尽力清理：测试服务端连接
	br := bufio.NewReader(c)
	for {
		head, body, ok := readRequest(br)
		if !ok {
			return
		}
		s.mu.Lock()
		s.reqs = append(s.reqs, head)
		s.body = append(s.body, body)
		n := len(s.reqs)
		s.mu.Unlock()
		out := reply(n, head)
		if out == nil {
			time.Sleep(time.Hour) // 故意不应答，让客户端超时；连接随测试进程结束
			return
		}
		if _, err := c.Write(out); err != nil {
			return
		}
		if strings.Contains(strings.ToLower(head), "connection: close") {
			return
		}
	}
}

// addr 返回 host:port。
func (s *rawServer) addr() string { return s.ln.Addr().String() }

// request 返回第 n 个请求（从 1 起）的头文本。
func (s *rawServer) request(n int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reqs[n-1]
}

// count 返回已收到的请求数。
func (s *rawServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

// conns 返回已接受的连接数。
func (s *rawServer) conns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn
}

// ok200 返回一个带正文的 200 应答。
func ok200(body string) []byte {
	return []byte(fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(body), body))
}

// headerSet 把请求头文本转成「小写名字 -> 值」的集合，第一行（请求行）单独返回。
func headerSet(head string) (string, map[string]string) {
	lines := strings.Split(strings.TrimRight(head, "\n"), "\n")
	set := map[string]string{}
	for _, l := range lines[1:] {
		k, v, _ := strings.Cut(l, ": ")
		set[strings.ToLower(k)] = v
	}
	return lines[0], set
}

// goldenHookHeaders 读官方版录下来的 on_server_started 请求头，作为默认请求头的标准。
func goldenHookHeaders(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/golden/conformance/TestHook_serverStarted.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Observations []struct {
			Kind    string `json:"kind"`
			Request struct {
				Headers []struct{ Name, Value string } `json:"headers"`
			} `json:"request"`
		} `json:"observations"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	set := map[string]string{}
	for _, h := range g.Observations[0].Request.Headers {
		set[strings.ToLower(h.Name)] = h.Value
	}
	return set
}

// TestDo_defaultHeadersMatchOfficial 覆盖：默认请求头的名字集合和值与官方版发给 Hook 接收器的请求一致
// （Accept、Accept-Language、Connection、User-Agent、Host，POST 带体时还有 Content-Length 和 Content-Type）。
func TestDo_defaultHeadersMatchOfficial(t *testing.T) {
	gold := goldenHookHeaders(t)
	srv := startRaw(t, func(int, string) []byte { return ok200("ok") })
	body := []byte("a=1")
	_, err := New().Do(context.Background(), "http://"+srv.addr()+"/index/hook/x", Options{
		Method: "POST", Body: body, Header: map[string]string{"Content-Type": "application/json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	line, got := headerSet(srv.request(1))
	if line != "POST /index/hook/x HTTP/1.1" {
		t.Fatalf("请求行 = %q", line)
	}
	for k, want := range gold {
		switch k {
		case "content-length":
			if got[k] != "3" {
				t.Fatalf("content-length = %q", got[k])
			}
		case "host":
			if got[k] != srv.addr() {
				t.Fatalf("host = %q", got[k])
			}
		default:
			if got[k] != want {
				t.Fatalf("头 %s = %q，官方版是 %q", k, got[k], want)
			}
		}
	}
	if len(got) != len(gold) {
		t.Fatalf("头个数 %d 与官方版 %d 不同：%v", len(got), len(gold), got)
	}
}

// TestDo_formContentTypeAndCharSet 覆盖：调用方没设 Content-Type 时，有体的请求用表单类型加字符集（默认 utf-8，可改）。
func TestDo_formContentTypeAndCharSet(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte { return ok200("") })
	for _, cs := range []string{"", "gbk"} {
		if _, err := New().Do(context.Background(), "http://"+srv.addr()+"/", Options{Method: "POST", Body: []byte("x=1"), CharSet: cs}); err != nil {
			t.Fatal(err)
		}
	}
	_, h1 := headerSet(srv.request(1))
	_, h2 := headerSet(srv.request(2))
	if h1["content-type"] != "application/x-www-form-urlencoded; charset=utf-8" || h2["content-type"] != "application/x-www-form-urlencoded; charset=gbk" {
		t.Fatalf("content-type = %q / %q", h1["content-type"], h2["content-type"])
	}
}

// TestDo_getHasNoBodyHeaders 覆盖：没有请求体时不发 Content-Length 和 Content-Type，也不带 Accept-Encoding。
func TestDo_getHasNoBodyHeaders(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte { return ok200("") })
	if _, err := New().Do(context.Background(), "http://"+srv.addr()+"/p?a=1", Options{}); err != nil {
		t.Fatal(err)
	}
	line, h := headerSet(srv.request(1))
	if line != "GET /p?a=1 HTTP/1.1" {
		t.Fatalf("请求行 = %q", line)
	}
	for _, k := range []string{"content-length", "content-type", "accept-encoding"} {
		if _, ok := h[k]; ok {
			t.Fatalf("不应该有头 %s", k)
		}
	}
	if h["user-agent"] != version.ServerName() {
		t.Fatalf("user-agent = %q", h["user-agent"])
	}
}

// TestDo_emptyBodyNeverSendsContentLength 覆盖：没有请求体时，不管什么方法都不写 Content-Length 和 Transfer-Encoding
// （官方版只在请求体非空时才写 Content-Length）；连续两个请求复用同一条连接；请求体非空时照常写长度。
func TestDo_emptyBodyNeverSendsContentLength(t *testing.T) {
	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		t.Run(method, func(t *testing.T) {
			srv := startRaw(t, func(int, string) []byte { return ok200("") })
			c := New()
			for range 2 {
				if _, err := c.Do(context.Background(), "http://"+srv.addr()+"/p", Options{Method: method}); err != nil {
					t.Fatal(err)
				}
			}
			for n := 1; n <= 2; n++ {
				line, h := headerSet(srv.request(n))
				if line != method+" /p HTTP/1.1" {
					t.Fatalf("第 %d 个请求的请求行 = %q", n, line)
				}
				for _, k := range []string{"content-length", "transfer-encoding"} {
					if v, ok := h[k]; ok {
						t.Fatalf("第 %d 个请求不应该有头 %s，实际 %q", n, k, v)
					}
				}
			}
			if srv.conns() != 1 {
				t.Fatalf("两次请求应复用同一条连接，实际 %d 条", srv.conns())
			}
		})
	}
}

// TestDo_nonEmptyBodyKeepsContentLength 覆盖：POST、PUT、PATCH、DELETE 带非空请求体时照常写 Content-Length，体原样送达。
func TestDo_nonEmptyBodyKeepsContentLength(t *testing.T) {
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			srv := startRaw(t, func(int, string) []byte { return ok200("") })
			if _, err := New().Do(context.Background(), "http://"+srv.addr()+"/p", Options{Method: method, Body: []byte("k=v")}); err != nil {
				t.Fatal(err)
			}
			_, h := headerSet(srv.request(1))
			if h["content-length"] != "3" {
				t.Fatalf("content-length = %q，应为 3", h["content-length"])
			}
			if string(srv.body[0]) != "k=v" {
				t.Fatalf("体 = %q", srv.body[0])
			}
		})
	}
}

// TestBuildRequest_emptyBodyShape 覆盖：没有请求体的 POST、PUT、PATCH 声明 identity 传输编码、长度写 0，并带能重放出空体的 GetBody
// （复用的连接在写出任何内容之前失效时，标准库要靠它才会像没有体的请求那样自动重试）；GET、HEAD、DELETE 保持标准库原样。
func TestBuildRequest_emptyBodyShape(t *testing.T) {
	for _, method := range []string{"POST", "PUT", "PATCH"} {
		req, err := buildRequest(context.Background(), "http://h/p", method, nil, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if len(req.TransferEncoding) != 1 || req.TransferEncoding[0] != "identity" || req.ContentLength != 0 {
			t.Fatalf("%s: TransferEncoding=%v ContentLength=%d", method, req.TransferEncoding, req.ContentLength)
		}
		if req.GetBody == nil {
			t.Fatalf("%s: 缺少 GetBody", method)
		}
		replay, err := req.GetBody()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(replay)
		if err != nil || len(data) != 0 {
			t.Fatalf("%s: 重放出的体 = %q, %v", method, data, err)
		}
		if err := replay.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, method := range []string{"GET", "HEAD", "DELETE"} {
		req, err := buildRequest(context.Background(), "http://h/p", method, nil, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if req.GetBody != nil || len(req.TransferEncoding) != 0 {
			t.Fatalf("%s: 不应改动请求体设置，GetBody=%v TransferEncoding=%v", method, req.GetBody != nil, req.TransferEncoding)
		}
	}
}

// TestDo_userHeadersWin 覆盖：调用方设置的头优先于默认头，名字不区分大小写；Host 可以改写。
func TestDo_userHeadersWin(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte { return ok200("") })
	_, err := New().Do(context.Background(), "http://"+srv.addr()+"/", Options{Header: map[string]string{
		"user-agent": "me", "ACCEPT": "text/plain", "Host": "example.com", "X-Extra": "1",
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, h := headerSet(srv.request(1))
	if h["user-agent"] != "me" || h["accept"] != "text/plain" || h["host"] != "example.com" || h["x-extra"] != "1" {
		t.Fatalf("头 = %v", h)
	}
}

// TestDo_userInfoBecomesBasicAuth 覆盖：地址里的 user:pass@ 变成 Authorization: Basic（对原文做 Base64），Host 里不含用户信息。
func TestDo_userInfoBecomesBasicAuth(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte { return ok200("") })
	if _, err := New().Do(context.Background(), "http://u:p%40ss@"+srv.addr()+"/", Options{}); err != nil {
		t.Fatal(err)
	}
	_, h := headerSet(srv.request(1))
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("u:p%40ss")) // 官方版对 @ 之前的原文直接做 Base64，不解码
	if h["authorization"] != want || h["host"] != srv.addr() {
		t.Fatalf("authorization=%q host=%q", h["authorization"], h["host"])
	}
}

// TestDo_invalidURL 覆盖：非 http/https 协议、空串、没有主机时返回官方版的错误文字。
func TestDo_invalidURL(t *testing.T) {
	for _, u := range []string{"", "ftp://x/", "rtsp://127.0.0.1/a", "http://", "://", "127.0.0.1:80/a"} {
		_, err := New().Do(context.Background(), u, Options{})
		if err == nil || err.Error() != "非法的http url:"+u {
			t.Fatalf("%q 的错误 = %v", u, err)
		}
	}
}

// TestDo_redirectFollowed 覆盖：301、302、303、307 被跟随，方法不变、体不再发送、Content-Length 和 Content-Type 不再带，Host 随新地址。
func TestDo_redirectFollowed(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			srv := startRaw(t, func(n int, _ string) []byte {
				if n == 1 {
					return []byte(fmt.Sprintf("HTTP/1.1 %d X\r\nLocation: /next?x=1\r\nContent-Length: 0\r\n\r\n", status))
				}
				return ok200("final")
			})
			resp, err := New().Do(context.Background(), "http://"+srv.addr()+"/a", Options{Method: "POST", Body: []byte("k=v")})
			if err != nil {
				t.Fatal(err)
			}
			if string(resp.Body) != "final" || resp.Status != 200 || !strings.HasSuffix(resp.URL, "/next?x=1") {
				t.Fatalf("响应 = %d %q %s", resp.Status, resp.Body, resp.URL)
			}
			line, h := headerSet(srv.request(2))
			if line != "POST /next?x=1 HTTP/1.1" {
				t.Fatalf("跳转后的请求行 = %q", line)
			}
			if _, ok := h["content-type"]; ok {
				t.Fatalf("跳转后不应再带 Content-Type：%v", h)
			}
			if _, ok := h["content-length"]; ok {
				t.Fatalf("跳转后不应带 Content-Length（官方版没有体时从不写这个头）：%v", h)
			}
			if string(srv.body[1]) != "" {
				t.Fatalf("跳转后的体 = %q", srv.body[1])
			}
		})
	}
}

// TestDo_redirectNotFollowed 覆盖：300、304、308 和普通 200 不是要跟随的跳转，原样当响应返回。
func TestDo_redirectNotFollowed(t *testing.T) {
	for _, status := range []int{300, 304, 308, 200} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			srv := startRaw(t, func(int, string) []byte {
				return []byte(fmt.Sprintf("HTTP/1.1 %d X\r\nLocation: /next\r\nContent-Length: 0\r\n\r\n", status))
			})
			resp, err := New().Do(context.Background(), "http://"+srv.addr()+"/a", Options{})
			if err != nil {
				t.Fatal(err)
			}
			if resp.Status != status || srv.count() != 1 {
				t.Fatalf("状态 %d、请求数 %d", resp.Status, srv.count())
			}
		})
	}
}

// TestDo_redirectLocationForms 覆盖：Location 是绝对地址、相对路径、跨主机地址都能正确合成。
func TestDo_redirectLocationForms(t *testing.T) {
	other := startRaw(t, func(int, string) []byte { return ok200("other") })
	cases := map[string]string{
		"绝对":   "http://" + other.addr() + "/abs",
		"相对目录": "sub/page",
		"根路径":  "/root",
	}
	for name, loc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := startRaw(t, func(n int, _ string) []byte {
				if n == 1 {
					return []byte("HTTP/1.1 302 Found\r\nLocation: " + loc + "\r\nContent-Length: 0\r\n\r\n")
				}
				return ok200("here")
			})
			resp, err := New().Do(context.Background(), "http://"+srv.addr()+"/dir/start", Options{})
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"绝对": "other", "相对目录": "here", "根路径": "here"}[name]
			if string(resp.Body) != want {
				t.Fatalf("正文 = %q，想要 %q", resp.Body, want)
			}
			if name == "相对目录" && !strings.HasSuffix(resp.URL, "/dir/sub/page") {
				t.Fatalf("最终地址 = %s", resp.URL)
			}
		})
	}
}

// TestDo_redirectMissingLocation 覆盖：跳转状态码但没有 Location 时，返回官方版的错误文字。
func TestDo_redirectMissingLocation(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte { return []byte("HTTP/1.1 302 Found\r\nContent-Length: 0\r\n\r\n") })
	_, err := New().Do(context.Background(), "http://"+srv.addr()+"/", Options{})
	if err == nil || err.Error() != "未找到Location字段(跳转url)" {
		t.Fatalf("err = %v", err)
	}
}

// TestDo_redirectLoopBounded 覆盖：两个地址互相跳转时，跳转次数到达上限就停下并把最后一个跳转当响应返回，不会死循环。
func TestDo_redirectLoopBounded(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte {
		return []byte("HTTP/1.1 302 Found\r\nLocation: /again\r\nContent-Length: 0\r\n\r\n")
	})
	resp, err := New().Do(context.Background(), "http://"+srv.addr()+"/", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != 302 || srv.count() != maxRedirects+1 {
		t.Fatalf("状态 %d、请求数 %d", resp.Status, srv.count())
	}
}

// TestDo_bodyEndings 覆盖：Content-Length、分块、读到连接关闭三种结束方式都能拿到完整正文。
func TestDo_bodyEndings(t *testing.T) {
	cases := map[string]string{
		"长度":   "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello",
		"分块":   "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nhel\r\n2\r\nlo\r\n0\r\n\r\n",
		"关闭结束": "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\nhello",
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			resp, err := New().Do(context.Background(), "http://"+closingServer(t, raw)+"/", Options{})
			if err != nil || string(resp.Body) != "hello" {
				t.Fatalf("resp=%v err=%v", resp, err)
			}
		})
	}
}

// closingServer 启动一个写完 raw 就立刻关闭连接的服务端。
func closingServer(t *testing.T, raw string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() }) // 尽力清理：测试结束
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, _ = http.ReadRequest(bufio.NewReader(c)) // 尽力清理：只是把请求读掉再应答
				_, _ = io.WriteString(c, raw)               // 尽力清理：对端可能已经不读了
				_ = c.Close()                               // 尽力清理：测试服务端按脚本关连接
			}()
		}
	}()
	return ln.Addr().String()
}

// TestDo_midStreamClose 覆盖：连接中途关闭时，按官方版规则判成功或失败。
func TestDo_midStreamClose(t *testing.T) {
	cases := []struct {
		name, raw string
		wantErr   string // 空表示成功
		wantBody  string
	}{
		{"声明5字节只给3字节", "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhel", errTextEOF, ""},
		{"没声明长度但收到过数据", "HTTP/1.1 200 OK\r\n\r\nhel", "", "hel"},
		{"没声明长度也没数据", "HTTP/1.1 200 OK\r\n\r\n", errTextEOF, ""},
		{"分块中途断开但收到过数据", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nhel\r\n", "", "hel"},
		{"分块一个字节都没有", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n", errTextNoBody, ""},
		{"长度为0", "HTTP/1.1 204 No Content\r\nContent-Length: 0\r\n\r\n", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := New().Do(context.Background(), "http://"+closingServer(t, tc.raw)+"/", Options{})
			if tc.wantErr == "" {
				if err != nil || string(resp.Body) != tc.wantBody {
					t.Fatalf("resp=%v err=%v", resp, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v，想要包含 %q", err, tc.wantErr)
			}
		})
	}
}

// TestDo_headRequest 覆盖：HEAD 的响应带 Content-Length 也不读正文，算成功。
func TestDo_headRequest(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte { return []byte("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n") })
	resp, err := New().Do(context.Background(), "http://"+srv.addr()+"/", Options{Method: "HEAD"})
	if err != nil || resp.Status != 200 || len(resp.Body) != 0 {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
}

// TestDo_headerTimeout 覆盖：服务端收到请求后不应答，超过等响应头的时间返回官方版的文字。
func TestDo_headerTimeout(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte { return nil })
	start := time.Now()
	_, err := New().Do(context.Background(), "http://"+srv.addr()+"/", Options{HeaderTimeout: 150 * time.Millisecond})
	if err == nil || err.Error() != errTextHeaderTimeout {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("耗时 %v 太久", d)
	}
}

// TestDo_bodyTimeout 覆盖：响应头来了但正文迟迟不到，超过两次收数据的间隔返回官方版的文字；收到过数据的话按「没声明长度」规则不算失败，
// 所以这里声明了更大的长度并且一个字节也没发。
func TestDo_bodyTimeout(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte { return []byte("HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\n") })
	_, err := New().Do(context.Background(), "http://"+srv.addr()+"/", Options{BodyTimeout: 150 * time.Millisecond})
	if err == nil || err.Error() != errTextBodyTimeout {
		t.Fatalf("err = %v", err)
	}
}

// TestDo_completeTimeout 覆盖：设了总超时就用总超时的文字，并且它取代等响应头的超时。
func TestDo_completeTimeout(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte { return nil })
	_, err := New().Do(context.Background(), "http://"+srv.addr()+"/", Options{CompleteTimeout: 150 * time.Millisecond, HeaderTimeout: time.Hour})
	if err == nil || err.Error() != errTextCompleteTimeout {
		t.Fatalf("err = %v", err)
	}
}

// TestDo_contextCancel 覆盖：调用方取消 context 时请求立刻结束，错误是取消而不是超时文字。
func TestDo_contextCancel(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte { return nil })
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond) // 让请求先发出去，再取消
		cancel()
	}()
	_, err := New().Do(ctx, "http://"+srv.addr()+"/", Options{HeaderTimeout: time.Hour})
	if err == nil || err.Error() == errTextHeaderTimeout {
		t.Fatalf("err = %v", err)
	}
}

// TestDo_connectRefused 覆盖：连接被拒绝时错误文字是官方版的 "connection refused"。
func TestDo_connectRefused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = New().Do(context.Background(), "http://"+addr+"/", Options{})
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("err = %v", err)
	}
}

// TestDo_keepAliveReusesConnection 覆盖：默认长连接，连续两次请求复用同一条连接；NoKeepAlive 时每次新连接且发 Connection: close。
func TestDo_keepAliveReusesConnection(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte { return ok200("x") })
	c := New()
	for range 2 {
		if _, err := c.Do(context.Background(), "http://"+srv.addr()+"/", Options{}); err != nil {
			t.Fatal(err)
		}
	}
	if srv.conns() != 1 {
		t.Fatalf("长连接应当复用，实际连接数 %d", srv.conns())
	}
	srv2 := startRaw(t, func(int, string) []byte { return ok200("x") })
	for range 2 {
		if _, err := c.Do(context.Background(), "http://"+srv2.addr()+"/", Options{NoKeepAlive: true}); err != nil {
			t.Fatal(err)
		}
	}
	_, h := headerSet(srv2.request(1))
	if srv2.conns() != 2 || h["connection"] != "close" {
		t.Fatalf("连接数 %d，Connection=%q", srv2.conns(), h["connection"])
	}
}

// TestDo_https 覆盖：自签名证书默认被拒绝，设置 IgnoreInvalidCert 后可以访问。
func TestDo_https(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "secure") })) // 尽力清理：测试处理器写失败无需处理
	t.Cleanup(ts.Close)
	if _, err := New().Do(context.Background(), ts.URL, Options{}); err == nil {
		t.Fatal("没忽略证书错误时应当失败")
	}
	resp, err := New().Do(context.Background(), ts.URL, Options{IgnoreInvalidCert: true})
	if err != nil || string(resp.Body) != "secure" {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
}

// TestDo_concurrent 覆盖：多个 goroutine 共用一个 Client 同时请求，配合 -race 检查数据竞争。
func TestDo_concurrent(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.URL.Path) })) // 尽力清理：测试处理器写失败无需处理
	t.Cleanup(ts.Close)
	c := New()
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path := fmt.Sprintf("/p%d", i)
			resp, err := c.Do(context.Background(), ts.URL+path, Options{NoKeepAlive: i%2 == 0})
			if err != nil || string(resp.Body) != path {
				t.Errorf("路径 %s: resp=%v err=%v", path, resp, err)
			}
		}()
	}
	wg.Wait()
}

// TestDo_bodyTooLarge 覆盖：响应体超过上限时报错而不是耗尽内存（Go 版自己的保护）。
func TestDo_bodyTooLarge(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte { return ok200(strings.Repeat("a", 4096)) })
	_, err := New().Do(context.Background(), "http://"+srv.addr()+"/", Options{MaxBodyBytes: 1024})
	if err == nil || !errors.Is(err, errBodyTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

// TestDo_defaultMaxBody64MiB 覆盖：未设 MaxBodyBytes 时默认最多读 64 MiB，再多返回 errBodyTooLarge。
func TestDo_defaultMaxBody64MiB(t *testing.T) {
	const over = (64 << 20) + 1
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(over))
		_, _ = io.CopyN(w, zeroReader{}, over) // 尽力清理：客户端读到上限就会断开，写失败属预期
	}))
	t.Cleanup(ts.Close)
	_, err := New().Do(context.Background(), ts.URL, Options{})
	if err == nil || !errors.Is(err, errBodyTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

// zeroReader 是无限个零字节的阅读器，用来构造超大响应体而不占大量内存。
type zeroReader struct{}

// Read 实现 io.Reader，每次填满 p 并返回无错误，供测试模拟对端持续发送。
func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

// TestDo_bodyLongerThanContentLength 覆盖：响应体比 Content-Length 声明的长时，标准库读满即成功、不报官方版的超长错误（已登记偏差）。
func TestDo_bodyLongerThanContentLength(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte {
		return []byte("HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\nhelLO")
	})
	resp, err := New().Do(context.Background(), "http://"+srv.addr()+"/", Options{})
	if err != nil || string(resp.Body) != "hel" {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
}

// TestDo_doesNotStoreOrSendCookie 覆盖：不记录 Set-Cookie，后续请求也不会带 Cookie 头（已登记偏差）。
func TestDo_doesNotStoreOrSendCookie(t *testing.T) {
	srv := startRaw(t, func(n int, _ string) []byte {
		if n == 1 {
			return []byte("HTTP/1.1 200 OK\r\nSet-Cookie: sid=abc\r\nContent-Length: 0\r\n\r\n")
		}
		return ok200("")
	})
	c := New()
	if _, err := c.Do(context.Background(), "http://"+srv.addr()+"/", Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), "http://"+srv.addr()+"/", Options{}); err != nil {
		t.Fatal(err)
	}
	if h := srv.request(2); strings.Contains(strings.ToLower(h), "cookie:") {
		t.Fatalf("第二个请求不应带 Cookie：%q", h)
	}
}

// TestDo_redirect300AcceptsOracleReason 覆盖：收到 300 时不跟随；线路上 reason 是官方版的 Multiple Choice 也能正常读完。
func TestDo_redirect300AcceptsOracleReason(t *testing.T) {
	srv := startRaw(t, func(int, string) []byte {
		return []byte("HTTP/1.1 300 Multiple Choice\r\nLocation: /next\r\nContent-Length: 0\r\n\r\n")
	})
	resp, err := New().Do(context.Background(), "http://"+srv.addr()+"/", Options{})
	if err != nil || resp.Status != 300 || srv.count() != 1 {
		t.Fatalf("status=%d count=%d err=%v", resp.Status, srv.count(), err)
	}
}

type officialRequest struct {
	Method, Target string
	Headers        []struct{ Name, Value string }
}

// officialSecondRequest 读官方版 302 金样里第二次（跳转后）请求的方法、目标和请求头。
func officialSecondRequest(t *testing.T) officialRequest {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/golden/conformance/TestHTTPClient_followRedirect__s302.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Observations []struct {
			Request officialRequest `json:"request"`
		} `json:"observations"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g.Observations[1].Request
}

// TestDo_redirectMatchesOfficialGolden 覆盖：POST 被 302 跳转后的第二次请求，头集合与官方版录下的一致
// （方法不变、没有体、调用方设置的 Content-Type 保留、没有 Content-Length）。
func TestDo_redirectMatchesOfficialGolden(t *testing.T) {
	want := officialSecondRequest(t)
	srv := startRaw(t, func(n int, _ string) []byte {
		if n == 1 {
			return []byte("HTTP/1.1 302 Found\r\nLocation: /index/hook/redirected\r\nContent-Length: 0\r\n\r\n")
		}
		return ok200("")
	})
	_, err := New().Do(context.Background(), "http://"+srv.addr()+"/index/hook/on_server_started", Options{
		Method: "POST", Body: []byte("{}"), Header: map[string]string{"Content-Type": "application/json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	line, got := headerSet(srv.request(2))
	if line != want.Method+" "+want.Target+" HTTP/1.1" {
		t.Fatalf("请求行 = %q，官方版 %s %s", line, want.Method, want.Target)
	}
	wantSet := map[string]string{}
	for _, h := range want.Headers {
		wantSet[strings.ToLower(h.Name)] = h.Value
	}
	for k, v := range wantSet {
		if k == "host" {
			v = srv.addr()
		}
		if got[k] != v {
			t.Fatalf("头 %s = %q，官方版 %q", k, got[k], v)
		}
	}
	if len(got) != len(wantSet) {
		t.Fatalf("头个数 %d 与官方版 %d 不同：%v", len(got), len(wantSet), got)
	}
}
