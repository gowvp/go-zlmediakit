package shellwire

import (
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	// testWait 是单测里等事件的兜底时间，事件正常到达时立刻返回，不会真的等这么久。
	testWait = 5 * time.Second
	// testQuiet 是单测里的负向观察窗口。
	testQuiet = 150 * time.Millisecond
	// bigWrite 是「服务端中途关闭」用例里写出的数据量，大到超过套接字缓冲，保证写的过程中能看到对端关闭。
	bigWrite = 8 << 20
)

// writeTo 把 s 写给 c；写失败记成测试失败（假服务在自己的 goroutine 里运行，所以不能用 Fatal）。
func writeTo(t *testing.T, c net.Conn, s string) {
	t.Helper()
	if _, err := c.Write([]byte(s)); err != nil {
		t.Errorf("假服务写 %q 失败: %v", s, err)
	}
}

// closeConn 关闭 c；关闭失败记成测试失败。
func closeConn(t *testing.T, c net.Conn) {
	t.Helper()
	if err := c.Close(); err != nil {
		t.Errorf("关闭连接: %v", err)
	}
}

// fakeServer 启动一个只处理一条连接的假服务，handle 在连接上运行，运行完就关闭连接；返回它的地址。
func fakeServer(t *testing.T, handle func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() }) // 尽力清理：测试结束
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }() // 尽力清理：假服务处理完毕
		handle(conn)
	}()
	return ln.Addr().String()
}

// holdOpen 返回一个通道：假服务读它就保持连接不关，测试结束时自动放开。
func holdOpen(t *testing.T) chan struct{} {
	t.Helper()
	ch := make(chan struct{})
	t.Cleanup(func() { close(ch) })
	return ch
}

// pipeSession 返回一个连着内存管道的 Session 和管道另一端：写进另一端的每一块数据，
// Session 恰好分一次读到，所以可以确定地构造「内容被拆成几次到达」。
func pipeSession(t *testing.T) (*Session, net.Conn) {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() {
		_ = client.Close() // 尽力清理：测试结束
		_ = server.Close() // 尽力清理：测试结束
	})
	return &Session{conn: client}, server
}

// mustDial 连接假服务，失败就终止测试。
func mustDial(t *testing.T, addr string) *Session {
	t.Helper()
	s, err := Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() }) // 尽力清理：测试结束
	return s
}

// TestReadUntil_acrossChunks 提示符被拆成两次到达时也能等到，返回的是到结尾为止的全部内容。
func TestReadUntil_acrossChunks(t *testing.T) {
	s, peer := pipeSession(t)
	go func() {
		writeTo(t, peer, "hello lo")
		writeTo(t, peer, "gin: ")
	}()
	got, err := s.ReadUntil("login: ", testWait)
	if err != nil || got != "hello login: " {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

// TestReadUntil_closedBeforeSuffix 连接在等到结尾之前被关闭，要报错，并且把已收到的内容带在错误里。
func TestReadUntil_closedBeforeSuffix(t *testing.T) {
	s, peer := pipeSession(t)
	go func() {
		writeTo(t, peer, "bye")
		closeConn(t, peer)
	}()
	got, err := s.ReadUntil("# ", testWait)
	if err == nil || got != "bye" || !strings.Contains(err.Error(), `"bye"`) {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

// TestReadUntil_timeout 一直等不到结尾要在兜底时间到了之后报超时错误。
func TestReadUntil_timeout(t *testing.T) {
	s, _ := pipeSession(t) // 尽力清理：单测无需对端句柄
	_, err := s.ReadUntil("x", testQuiet)
	if err == nil || !isTimeout(err) {
		t.Fatalf("应当是超时错误: %v", err)
	}
}

// TestReadWindow_quiet 窗口内没有数据时返回空串，连接仍然是开着的。
func TestReadWindow_quiet(t *testing.T) {
	s, _ := pipeSession(t) // 尽力清理：单测无需对端句柄
	got, closed, err := s.ReadWindow(testQuiet)
	if err != nil || got != "" || closed {
		t.Fatalf("got=%q closed=%v err=%v", got, closed, err)
	}
}

// TestReadWindow_dataThenClose 窗口内先收到数据再被关闭：数据照样返回，closed 为真，并且提前结束不等满窗口。
func TestReadWindow_dataThenClose(t *testing.T) {
	s, peer := pipeSession(t)
	go func() {
		writeTo(t, peer, "last words")
		closeConn(t, peer)
	}()
	start := time.Now()
	got, closed, err := s.ReadWindow(testWait)
	if err != nil || got != "last words" || !closed {
		t.Fatalf("got=%q closed=%v err=%v", got, closed, err)
	}
	if time.Since(start) > testWait/2 {
		t.Fatalf("连接关闭后应提前结束，实际等了 %v", time.Since(start))
	}
}

// closePeerOnRead 让对端在最后一段数据读完后立即关闭，固定两次读取之间的时序。
type closePeerOnRead struct {
	net.Conn
	peer net.Conn
}

// Read 在把数据交给调用方之前关掉对端，保证下一次读取时管道已经收到关闭通知。
func (c closePeerOnRead) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 && err == nil {
		err = c.peer.Close()
	}
	return n, err
}

// TestReadWindow_peerClosedBeforeNextRead 验证对端在两次读取之间关闭时，仍能保留末段数据并立即识别 EOF。
func TestReadWindow_peerClosedBeforeNextRead(t *testing.T) {
	s, peer := pipeSession(t)
	s.conn = closePeerOnRead{Conn: s.conn, peer: peer}
	go writeTo(t, peer, "last words")
	start := time.Now()
	got, closed, err := s.ReadWindow(testWait)
	if err != nil || got != "last words" || !closed {
		t.Fatalf("got=%q closed=%v err=%v", got, closed, err)
	}
	if elapsed := time.Since(start); elapsed > testWait/2 {
		t.Fatalf("连接关闭后应提前结束，实际等了 %v", elapsed)
	}
}

// TestReadWindow_deadlineFailure 验证本端已关闭时仍返回设置截止时间的错误，避免误报对端正常断开。
func TestReadWindow_deadlineFailure(t *testing.T) {
	s, peer := pipeSession(t)
	if err := peer.SetReadDeadline(time.Now().Add(testWait)); err != nil {
		t.Fatal(err)
	}
	closeConn(t, s.conn)
	got, closed, err := s.ReadWindow(testWait)
	if !errors.Is(err, io.ErrClosedPipe) || got != "" || closed {
		t.Fatalf("got=%q closed=%v err=%v", got, closed, err)
	}
	if n, err := peer.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("对端应直接读到 EOF，实际 n=%d err=%v", n, err)
	}
}

// TestReadToClose_ok 服务端关闭连接时返回关闭前的全部内容。
func TestReadToClose_ok(t *testing.T) {
	addr := fakeServer(t, func(c net.Conn) { writeTo(t, c, "bye\r\n") })
	s := mustDial(t, addr)
	got, err := s.ReadToClose(testWait)
	if err != nil || got != "bye\r\n" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

// TestReadToClose_stillOpen 连接没有被关闭要报错：这是「应该断开却没断开」的失败。
func TestReadToClose_stillOpen(t *testing.T) {
	s, _ := pipeSession(t) // 尽力清理：单测无需对端句柄
	if _, err := s.ReadToClose(testQuiet); err == nil || !strings.Contains(err.Error(), "没有被服务端关闭") {
		t.Fatalf("应当报连接未关闭: %v", err)
	}
}

// TestReadWindow_overflow 对端一直发数据时，超过单次观察上限要报错而不是无限读。
func TestReadWindow_overflow(t *testing.T) {
	s, peer := pipeSession(t)
	go func() {
		chunk := []byte(strings.Repeat("x", readChunk))
		for range maxObserved/readChunk + 2 {
			if _, err := peer.Write(chunk); err != nil {
				return
			}
		}
	}()
	if _, _, err := s.ReadWindow(testWait); !errors.Is(err, ErrOverflow) {
		t.Fatalf("应当报 ErrOverflow: %v", err)
	}
}

// echoUpper 返回一个假服务处理函数：先发 login: 横幅，读到一行就回它的大写加提示符，读到 quit 就断开。
func echoUpper(t *testing.T) func(net.Conn) {
	return func(c net.Conn) {
		writeTo(t, c, "login: ")
		buf := make([]byte, 256)
		for {
			n, err := c.Read(buf)
			if err != nil {
				return
			}
			line := strings.TrimSpace(string(buf[:n]))
			if line == "quit" {
				return
			}
			writeTo(t, c, strings.ToUpper(line)+"\r\n# ")
		}
	}
}

// TestRun_steps 脚本按顺序执行：先只观察横幅，再发命令等提示符，最后发 quit 等断开；每步结果都对。
func TestRun_steps(t *testing.T) {
	addr := fakeServer(t, echoUpper(t))
	steps := []Step{
		{Until: "login: "},
		{Send: "abc\r\n", Until: "# "},
		{Send: "quit\r\n", Close: true},
	}
	got, err := Run(addr, steps, Timing{Wait: testWait, Quiet: testQuiet})
	if err != nil {
		t.Fatal(err)
	}
	want := []Result{
		{Send: `""`, Recv: "login: "},
		{Send: `"abc\r\n"`, Recv: "ABC\r\n# "},
		{Send: `"quit\r\n"`, Closed: true},
	}
	if len(got) != len(want) {
		t.Fatalf("结果数 %d，期望 %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 步 = %+v，期望 %+v", i+1, got[i], want[i])
		}
	}
}

// TestRun_quietStep 负向观察：服务端有回应时 Recv 带着内容，连接仍开着。
func TestRun_quietStep(t *testing.T) {
	hold := holdOpen(t)
	addr := fakeServer(t, func(c net.Conn) {
		buf := make([]byte, 16)
		if _, err := c.Read(buf); err != nil {
			return
		}
		writeTo(t, c, "late")
		<-hold
	})
	got, err := Run(addr, []Step{{Send: "x", Quiet: true}}, Timing{Wait: testWait, Quiet: testQuiet})
	if err != nil || len(got) != 1 || got[0].Recv != "late" || got[0].Closed {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

// TestRun_quietStepSilent 服务端始终不回应时，负向观察的 Recv 为空、连接未关闭。
func TestRun_quietStepSilent(t *testing.T) {
	hold := holdOpen(t)
	addr := fakeServer(t, func(net.Conn) { <-hold })
	got, err := Run(addr, []Step{{Send: "x", Quiet: true}}, Timing{Wait: testWait, Quiet: testQuiet})
	if err != nil || len(got) != 1 || got[0].Recv != "" || got[0].Closed {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

// TestRun_sendOnlyStep 三种观察都没设置时只写不读，结果里 Recv 为空。
func TestRun_sendOnlyStep(t *testing.T) {
	hold := holdOpen(t)
	addr := fakeServer(t, func(net.Conn) { <-hold })
	got, err := Run(addr, []Step{{Send: "x"}}, Timing{Wait: testWait, Quiet: testQuiet})
	if err != nil || len(got) != 1 || got[0].Recv != "" || got[0].Closed {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

// TestReset_serverSeesReset 用 RST 断开时，假服务读到的是「连接被重置」，而不是正常结束。
func TestReset_serverSeesReset(t *testing.T) {
	readErr := make(chan error, 1)
	addr := fakeServer(t, func(c net.Conn) {
		_, err := c.Read(make([]byte, 16))
		readErr <- err
	})
	s := mustDial(t, addr)
	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	if err := <-readErr; err == nil || errors.Is(err, io.EOF) || !isReset(err) {
		t.Fatalf("假服务应当读到连接被重置，实际: %v", err)
	}
}

// TestReset_pipeUnsupported 不是 TCP 连接（内存管道）时不支持 RST，明确返回 ErrUnsupported。
func TestReset_pipeUnsupported(t *testing.T) {
	s, _ := pipeSession(t) // 尽力清理：单测无需对端句柄
	if err := s.Reset(); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("应当返回 ErrUnsupported: %v", err)
	}
}

// TestRun_beforeRunsBeforeSend Before 在这一步写出数据之前被调用：假服务读到数据时，Before 已经执行过。
func TestRun_beforeRunsBeforeSend(t *testing.T) {
	var called atomic.Bool
	sawBefore := make(chan bool, 1)
	addr := fakeServer(t, func(c net.Conn) {
		buf := make([]byte, 16)
		if _, err := c.Read(buf); err != nil {
			t.Errorf("假服务读失败: %v", err)
			return
		}
		sawBefore <- called.Load()
		writeTo(t, c, "ok# ")
	})
	steps := []Step{{Before: func() { called.Store(true) }, Send: "x", Until: "# "}}
	if _, err := Run(addr, steps, Timing{Wait: testWait, Quiet: testQuiet}); err != nil {
		t.Fatal(err)
	}
	if !<-sawBefore {
		t.Fatal("Before 应当在写出数据之前执行")
	}
}

// TestRun_failureCarriesPartialResults 第 2 步等不到提示符时，返回的错误指出是第几步，并且保留前面的结果。
func TestRun_failureCarriesPartialResults(t *testing.T) {
	addr := fakeServer(t, func(c net.Conn) { writeTo(t, c, "login: ") })
	got, err := Run(addr, []Step{{Until: "login: "}, {Send: "x\r\n", Until: "# "}}, Timing{Wait: testWait, Quiet: testQuiet})
	if err == nil || !strings.Contains(err.Error(), "第 2 步") || len(got) != 2 || got[0].Recv != "login: " {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

// TestRun_writeAfterServerClosed 服务端读到一点数据就关闭连接：对端还在写大块数据时写会出错，
// 这不算脚本失败，观察到的是「已关闭」。
func TestRun_writeAfterServerClosed(t *testing.T) {
	addr := fakeServer(t, func(c net.Conn) {
		buf := make([]byte, 16)
		if _, err := c.Read(buf); err != nil {
			t.Errorf("假服务读失败: %v", err)
		}
	})
	got, err := Run(addr, []Step{{Send: strings.Repeat("A", bigWrite), Close: true}}, Timing{Wait: testWait, Quiet: testQuiet})
	if err != nil || len(got) != 1 || !got[0].Closed {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

// TestRun_dialFailure 连不上服务时直接返回连接错误。
func TestRun_dialFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(addr, []Step{{Until: "x"}}, Timing{Wait: testWait, Quiet: testQuiet}); err == nil {
		t.Fatal("连不上服务应当报错")
	}
}

// TestIsClosedErr 关闭的几种表现都认：已关闭的连接、被重置、管道破裂、被远端强制关闭；其他错误不认。
func TestIsClosedErr(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{net.ErrClosed, true},
		{errors.New("read tcp: connection reset by peer"), true},
		{errors.New("write tcp: broken pipe"), true},
		{errors.New("wsarecv: An existing connection was forcibly closed by the remote host."), true},
		{errors.New("permission denied"), false},
	}
	for _, c := range cases {
		if got := isClosedErr(c.err); got != c.want {
			t.Errorf("isClosedErr(%v) = %v，期望 %v", c.err, got, c.want)
		}
	}
}
