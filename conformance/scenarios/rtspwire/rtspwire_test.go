package rtspwire

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeServer 启动一个最小的假 RTSP 服务：每个请求读到空行（有 Content-Length 就连正文读完），
// 回 200 并带上 CSeq 和固定的 Session；handler 返回 false 表示回完这个响应后关闭连接。
// 返回的句柄里有监听地址和请求行记录。
func fakeServer(t *testing.T, handler func(method string) (status string, keep bool)) *fake {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ln.Close() // 尽力清理：测试结束关监听
	})
	lines := make(chan string, 64)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() {
			_ = conn.Close() // 尽力清理：服务线程结束
		}()
		serveFake(conn, handler, lines)
	}()
	return &fake{addr: ln.Addr().String(), lines: lines}
}

// fake 是假服务的句柄：监听地址和服务端收到的请求行。
type fake struct {
	addr  string
	lines chan string
}

// requests 取出到现在为止服务端收到的全部请求行。
func (f *fake) requests() []string {
	var out []string
	for {
		select {
		case l := <-f.lines:
			out = append(out, l)
		default:
			return out
		}
	}
}

// serveFake 读请求并回应，直到连接结束或 handler 要求关闭。
func serveFake(conn net.Conn, handler func(string) (string, bool), lines chan<- string) {
	r := bufio.NewReader(conn)
	for {
		first, err := r.ReadString('\n')
		if err != nil {
			return
		}
		lines <- strings.TrimSpace(first)
		cseq, clen := "0", 0
		for {
			l, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if l == "\r\n" {
				break
			}
			if k, v, _ := strings.Cut(strings.TrimSpace(l), ":"); strings.EqualFold(k, "CSeq") {
				cseq = strings.TrimSpace(v)
			} else if strings.EqualFold(k, "Content-Length") {
				if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
					clen = n
				}
			}
		}
		if _, err := io.CopyN(io.Discard, r, int64(clen)); err != nil {
			return
		}
		method, _, _ := strings.Cut(first, " ")
		status, keep := handler(method)
		if _, err := fmt.Fprintf(conn, "RTSP/1.0 %s\r\nCSeq: %s\r\nSession: abc;timeout=60\r\nContent-Length: 2\r\n\r\nok", status, cseq); err != nil || !keep {
			return
		}
	}
}

// TestRequest 检查请求报文的拼法：CSeq 在第二行，头部按给定顺序，有正文才写 Content-Length。
func TestRequest(t *testing.T) {
	got := string(Request("ANNOUNCE", "rtsp://h/a", 3, [][2]string{{"X-A", "1"}}, "body"))
	want := "ANNOUNCE rtsp://h/a RTSP/1.0\r\nCSeq: 3\r\nX-A: 1\r\nContent-Length: 4\r\n\r\nbody"
	if got != want {
		t.Fatalf("got %q", got)
	}
	if got := string(Request("OPTIONS", "u", 1, nil, "")); got != "OPTIONS u RTSP/1.0\r\nCSeq: 1\r\n\r\n" {
		t.Fatalf("无正文: %q", got)
	}
}

// TestClient_readResponse 检查响应读取：状态行、头部、正文；对端关闭报 EOF；读超时报超时。
func TestClient_readResponse(t *testing.T) {
	fk := fakeServer(t, func(string) (string, bool) { return "454 Session Not Found", false })
	c, err := Dial(fk.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = c.Close() // 尽力清理：测试结束关连接
	}()
	if err := c.Write(Request("OPTIONS", "u", 7, nil, "")); err != nil {
		t.Fatal(err)
	}
	r, err := c.ReadResponse(2 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := r.Header("cseq"); !ok || r.Status != 454 || r.Reason != "Session Not Found" || v != "7" || r.Body != "ok" {
		t.Fatalf("响应 = %+v", r)
	}
	if !c.IsClosed(2 * time.Second) {
		t.Fatal("服务端回完就关，应当检测到关闭")
	}
	if _, err := c.ReadResponse(time.Second); err == nil {
		t.Fatal("连接已关，读响应应当失败")
	}
}

// TestClient_timeoutAndAlive 检查没有响应时读超时，并且 IsClosed 在连接还活着时返回 false。
func TestClient_timeoutAndAlive(t *testing.T) {
	fk := fakeServer(t, func(string) (string, bool) { return "200 OK", true })
	c, err := Dial(fk.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = c.Close() // 尽力清理：测试结束关连接
	}()
	if _, err := c.ReadResponse(100 * time.Millisecond); err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("应当读超时: %v", err)
	}
	if c.IsClosed(100 * time.Millisecond) {
		t.Fatal("连接还活着")
	}
}

// TestParseStatusLine 检查状态行的几种异常写法。
func TestParseStatusLine(t *testing.T) {
	for _, bad := range []string{"RTSP/1.0", "RTSP/1.0 abc OK", ""} {
		if _, err := parseStatusLine(bad); err == nil {
			t.Errorf("%q 应当解析失败", bad)
		}
	}
	r, err := parseStatusLine("RTSP/1.0 200")
	if err != nil || r.Status != 200 || r.Reason != "" {
		t.Fatalf("无状态文字: %+v %v", r, err)
	}
}

// TestPublisher_flow 检查推流流程：ANNOUNCE、按 m 段 SETUP（地址规则）、RECORD、探测 RTP 包，
// 以及第二个 SETUP 之后请求里带上服务端给的 Session。
func TestPublisher_flow(t *testing.T) {
	fk := fakeServer(t, func(string) (string, bool) { return "200 OK", true })
	addr := fk.addr
	p, err := NewPublisher(addr, "rtsp://"+addr+"/live/x")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = p.Close() // 尽力清理：测试结束关连接
	}()
	sdp := "v=0\r\nm=video 0 RTP/AVP 96\r\na=control:trackID=0\r\nm=audio 0 RTP/AVP 8\r\na=control:*\r\nm=audio 0 RTP/AVP 0\r\na=control:rtsp://other/a\r\n"
	if !p.Announce(sdp) || p.SetupAll(sdp) != 3 || !p.Record() {
		t.Fatalf("步骤失败: %+v", p.Steps)
	}
	if err := p.SendProbeRTP(); err != nil {
		t.Fatal(err)
	}
	want := []string{"ANNOUNCE rtsp://" + addr + "/live/x RTSP/1.0",
		"SETUP rtsp://" + addr + "/live/x/trackID=0 RTSP/1.0",
		"SETUP rtsp://" + addr + "/live/x/streamid=1 RTSP/1.0",
		"SETUP rtsp://other/a RTSP/1.0",
		"RECORD rtsp://" + addr + "/live/x RTSP/1.0"}
	if got := fk.requests(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("请求序列\n got: %q\nwant: %q", got, want)
	}
	if len(p.Steps) != 5 || p.Steps[4].Method != "RECORD" || p.Steps[0].Status != 200 {
		t.Fatalf("Steps = %+v", p.Steps)
	}
	if p.Conn() == nil {
		t.Fatal("Conn 不应为空")
	}
}

// TestPublisher_failures 检查失败时 Steps 的写法：服务端拒绝记状态码，连接被关记 closed，没有 SETUP 成功时不发探测包。
func TestPublisher_failures(t *testing.T) {
	fk := fakeServer(t, func(m string) (string, bool) {
		if m == "ANNOUNCE" {
			return "403 Forbidden", false
		}
		return "200 OK", true
	})
	addr := fk.addr
	p, err := NewPublisher(addr, "rtsp://"+addr+"/live/x")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = p.Close() // 尽力清理：测试结束关连接
	}()
	if p.Announce("v=0\r\n") || p.Steps[0].Status != 403 {
		t.Fatalf("Steps = %+v", p.Steps)
	}
	if p.Record() || p.Steps[1].Reason != "closed" {
		t.Fatalf("连接被关后应记 closed: %+v", p.Steps)
	}
	if err := p.SendProbeRTP(); err != nil {
		t.Fatal(err)
	}
}

// TestFramingCases 检查分帧用例文件的加载：Latin-1 字节、重复次数，以及目录为空、JSON 非法时报错。
func TestFramingCases(t *testing.T) {
	dir := t.TempDir()
	body := `{"note":"n","setup":true,"chunks":[[{"s":"a\u00ff"},{"s":"b","n":3}],[{"s":"z"}]]}`
	if err := os.WriteFile(filepath.Join(dir, "c1.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cases, err := LoadFramingCases(dir)
	if err != nil || len(cases) != 1 {
		t.Fatalf("加载失败: %v", err)
	}
	c := cases[0]
	if c.Name != "c1" || !c.Setup || string(c.Bytes(0)) != "a\xffbbb" || string(c.Bytes(1)) != "z" {
		t.Fatalf("用例 = %+v / %q", c, c.Bytes(0))
	}
	if _, err := LoadFramingCases(t.TempDir()); err == nil {
		t.Fatal("空目录应当报错")
	}
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFramingCases(dir); err == nil {
		t.Fatal("非法 JSON 应当报错")
	}
}
