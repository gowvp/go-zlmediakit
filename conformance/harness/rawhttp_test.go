package harness

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// startConnServer 在本机起一个 TCP 监听，每条连接交给 serve 处理；
// serve 需要长时间等待时应同时监听 done，测试结束时 done 会被关闭，监听器也会被关闭。
func startConnServer(t *testing.T, serve func(c net.Conn, done <-chan struct{})) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer func() {
					_ = c.Close() // 尽力清理：测试桩连接处理结束
				}()
				serve(c, done)
			})
		}
	})
	t.Cleanup(func() {
		close(done)
		_ = ln.Close() // 尽力清理：测试结束关闭监听
		wg.Wait()
	})
	return ln.Addr().String()
}

// mustDial 拨号到测试桩并在测试结束时关闭连接。
func mustDial(t *testing.T, addr string, timeout time.Duration) *HTTPConn {
	t.Helper()
	conn, err := dialHTTPConn(addr, timeout)
	if err != nil {
		t.Fatalf("拨号失败: %v", err)
	}
	t.Cleanup(func() {
		_ = conn.Close() // 尽力清理：测试结束关闭连接
	})
	return conn
}

// TestHTTPConn_keepAliveSequence 同一条连接上连发三个请求，响应按序对应，序号递增，服务端看到原样的请求。
func TestHTTPConn_keepAliveSequence(t *testing.T) {
	seen := make(chan string, 3)
	addr := startConnServer(t, func(c net.Conn, _ <-chan struct{}) {
		br := bufio.NewReader(c)
		for i := 1; ; i++ {
			req, err := readHTTPRequest(br, 1024)
			if err != nil {
				return
			}
			seen <- req.Method + " " + req.Target
			if _, err := fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: 1\r\n\r\n%d", i); err != nil {
				return
			}
		}
	})
	conn := mustDial(t, addr, 2*time.Second)
	for i := 1; i <= 3; i++ {
		resp, err := conn.RoundTrip(Request{Method: "GET", Target: "/r" + strconv.Itoa(i)})
		if err != nil || string(resp.Body) != strconv.Itoa(i) {
			t.Fatalf("第 %d 个请求: 体 %q, 错误 %v", i, resp.Body, err)
		}
		if conn.Seq() != i {
			t.Errorf("第 %d 个请求之后 Seq() = %d", i, conn.Seq())
		}
		if got := <-seen; got != "GET /r"+strconv.Itoa(i) {
			t.Errorf("服务端看到 %q", got)
		}
	}
}

// TestHTTPConn_noReuseAfterCloseDelimited 响应靠连接关闭收齐之后不能再发请求，且不增加序号。
func TestHTTPConn_noReuseAfterCloseDelimited(t *testing.T) {
	addr := startConnServer(t, func(c net.Conn, _ <-chan struct{}) {
		if _, err := readHTTPRequest(bufio.NewReader(c), 1024); err != nil {
			return // 请求没读完就关连接会让对端收到 RST，所以先读完请求再应答
		}
		if _, err := io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\npartial"); err != nil {
			return
		}
	})
	conn := mustDial(t, addr, 2*time.Second)
	resp, err := conn.RoundTrip(Request{Target: "/"})
	if err != nil || string(resp.Body) != "partial" {
		t.Fatalf("体 %q, 错误 %v", resp.Body, err)
	}
	_, err = conn.RoundTrip(Request{Target: "/"})
	if err == nil || err.Error() != "上一个响应以连接关闭结束，这条连接不能再发请求" {
		t.Fatalf("复用连接的错误 = %v", err)
	}
	if conn.Seq() != 1 {
		t.Errorf("Seq() = %d, 期望 1", conn.Seq())
	}
}

// timeoutErrRe 匹配带地址的超时错误，第一个捕获组是已读字节数。
func timeoutErrRe(prefix string) *regexp.Regexp {
	return regexp.MustCompile(`^` + prefix + `: read tcp 127\.0\.0\.1:\d+->127\.0\.0\.1:\d+: i/o timeout（已读 (\d+) 字节）$`)
}

// TestHTTPConn_timeouts 对端发了一半就不再发时：超时必须报错，已读字节数是真实收到的量；
// 无长度的体读到一半超时也必须报错，不能因为已经读到一些数据就当成功。
func TestHTTPConn_timeouts(t *testing.T) {
	cases := []struct {
		name, sent, prefix string
		wantRead           int
	}{
		{"状态行之前超时", "", "读状态行", 0},
		{"Content-Length 体读到一半", head200 + "Content-Length: 10\r\n\r\nabc", "读体", len(head200 + "Content-Length: 10\r\n\r\nabc")},
		{"无长度体读到一半", head200 + "\r\npart", "读体直到连接关闭", len(head200 + "\r\npart")},
		{"chunked 读到一半", chunkedHead + "5\r\nhe", "读体: 读块数据", len(chunkedHead + "5\r\nhe")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			addr := startConnServer(t, func(conn net.Conn, done <-chan struct{}) {
				if _, err := io.WriteString(conn, c.sent); err != nil {
					return
				}
				<-done
			})
			conn := mustDial(t, addr, 200*time.Millisecond)
			_, err := conn.RoundTrip(Request{Target: "/"})
			if err == nil {
				t.Fatal("期望超时错误")
			}
			m := timeoutErrRe(regexp.QuoteMeta(c.prefix)).FindStringSubmatch(err.Error())
			if m == nil {
				t.Fatalf("错误文案不符: %v", err)
			}
			got, atoiErr := strconv.Atoi(m[1])
			if atoiErr != nil || got != c.wantRead {
				t.Errorf("已读 %q（解析错误 %v）, 期望 %d 字节", m[1], atoiErr, c.wantRead)
			}
		})
	}
}

// TestHTTPConn_rawSentVerbatim 设了 Raw 就原样发出，一个字节都不改、不补头。
func TestHTTPConn_rawSentVerbatim(t *testing.T) {
	raw := "BADMETHOD  /x\x00y HTTP/9.9\r\nX:1\r\n\r\ntrailing"
	got := make(chan string, 1)
	addr := startConnServer(t, func(c net.Conn, _ <-chan struct{}) {
		buf := make([]byte, len(raw))
		if _, err := io.ReadFull(c, buf); err != nil {
			return
		}
		got <- string(buf)
		if _, err := io.WriteString(c, "HTTP/1.1 204 No Content\r\n\r\n"); err != nil {
			return
		}
	})
	conn := mustDial(t, addr, 2*time.Second)
	resp, err := conn.RoundTrip(Request{Method: "GET", Target: "/ignored", Raw: []byte(raw)})
	if err != nil || resp.Status != 204 {
		t.Fatalf("状态 %d, 错误 %v", resp.Status, err)
	}
	if s := <-got; s != raw {
		t.Errorf("服务端收到 %q, 期望 %q", s, raw)
	}
}

// TestDialHTTPConn_refused 连接被拒绝时返回拨号错误。
func TestDialHTTPConn_refused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := dialHTTPConn(addr, time.Second); err == nil {
		t.Fatal("端口已关闭，拨号应当失败")
	}
}

// TestHTTPConn_roundTripOnClosedConn 底层连接已经关闭时，设置超时就会失败，
// RoundTrip 必须把错误交给调用方，不能返回空响应当作成功。
func TestHTTPConn_roundTripOnClosedConn(t *testing.T) {
	client, server := net.Pipe()
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	conn := &HTTPConn{conn: client, br: bufio.NewReader(client), host: "pipe", timeout: time.Second}
	resp, err := conn.RoundTrip(Request{Method: "GET", Target: "/"})
	if err == nil {
		t.Fatalf("连接已关闭，RoundTrip 应当返回错误，实际响应 %+v", resp)
	}
	if conn.Seq() != 1 {
		t.Errorf("序号应在发请求前递增为 1，实际 %d", conn.Seq())
	}
}

// TestHTTPConn_headResponseHasNoBody 对 HEAD 请求，应答里即使带 Content-Length 也没有体：
// RoundTrip 立刻返回空体，同一条连接上的下一个请求仍然能正常收到完整应答。
func TestHTTPConn_headResponseHasNoBody(t *testing.T) {
	addr := startConnServer(t, func(c net.Conn, _ <-chan struct{}) {
		br := bufio.NewReader(c)
		for {
			req, err := readHTTPRequest(br, 1024)
			if err != nil {
				return
			}
			reply := "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\n"
			if req.Method != "HEAD" {
				reply += "abcde"
			}
			if _, err := io.WriteString(c, reply); err != nil {
				return
			}
		}
	})
	conn := mustDial(t, addr, 2*time.Second)
	head, err := conn.RoundTrip(Request{Method: "HEAD", Target: "/"})
	if err != nil || len(head.Body) != 0 || head.Status != 200 {
		t.Fatalf("HEAD: 状态 %d, 体 %q, 错误 %v", head.Status, head.Body, err)
	}
	get, err := conn.RoundTrip(Request{Method: "GET", Target: "/"})
	if err != nil || string(get.Body) != "abcde" {
		t.Fatalf("GET: 体 %q, 错误 %v", get.Body, err)
	}
}

// TestExpandRequestVars 目标、原始字节、体和每个头的值里的 {{变量}} 都会展开；
// 任何一处出现未知变量都返回带变量名的错误。
func TestExpandRequestVars(t *testing.T) {
	vars := newVarTable()
	vars.set("x", "1")
	req := Request{
		Target:  "/a/{{x}}",
		Raw:     []byte("raw{{x}}"),
		Body:    []byte("body{{x}}"),
		Headers: []Header{{"H1", "v{{x}}"}, {"H2", "{{x}}{{x}}"}},
	}
	if err := expandRequestVars(&req, vars); err != nil {
		t.Fatal(err)
	}
	if req.Target != "/a/1" || string(req.Raw) != "raw1" || string(req.Body) != "body1" ||
		req.Headers[0].Value != "v1" || req.Headers[1].Value != "11" {
		t.Fatalf("展开结果不对: %+v", req)
	}
	bad := []struct {
		name string
		req  Request
	}{
		{"目标", Request{Target: "/{{nope}}"}},
		{"原始字节", Request{Raw: []byte("{{nope}}")}},
		{"体", Request{Body: []byte("{{nope}}")}},
		{"第一个头", Request{Headers: []Header{{"H", "{{nope}}"}}}},
		{"第二个头", Request{Headers: []Header{{"A", "ok"}, {"H", "{{nope}}"}}}},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) {
			err := expandRequestVars(&c.req, vars)
			if err == nil || !strings.Contains(err.Error(), `未知变量 "nope"`) {
				t.Fatalf("错误 = %v", err)
			}
		})
	}
}

// httpPortServer 只回答 Ports()，用来给 doRawHTTP 指一个 HTTP 端口；调用别的方法会因为内嵌的接口为空而 panic，
// 这正好保证 doRawHTTP 只用到端口。
type httpPortServer struct {
	Server
	port int
}

// Ports 返回只有 HTTP 端口有值的端口块。
func (s httpPortServer) Ports() Ports { return Ports{HTTP: s.port} }

// TestDoRawHTTP_dialFailure 目标端口没人监听时返回错误，不能把空响应当成功。
func TestDoRawHTTP_dialFailure(t *testing.T) {
	_, portText, err := net.SplitHostPort(closedLocalPort(t))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := doRawHTTP(httpPortServer{port: port}, Request{Method: "GET", Target: "/", Timeout: time.Second}, newVarTable())
	if err == nil {
		t.Fatalf("端口没人监听，应当报错，实际响应 %+v", resp)
	}
}

// TestDoRawHTTP_unknownVariable 请求里的未知变量在拨号之前就报错。
func TestDoRawHTTP_unknownVariable(t *testing.T) {
	_, err := doRawHTTP(httpPortServer{port: 1}, Request{Target: "/{{nope}}"}, newVarTable())
	if err == nil || !strings.Contains(err.Error(), `未知变量 "nope"`) {
		t.Fatalf("错误 = %v", err)
	}
}
