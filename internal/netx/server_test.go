package netx

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// startTCP 启动一个回环上的 TCP 服务，返回服务、登记表和地址；测试结束自动关闭。
func startTCP(t *testing.T, opts TCPOptions, h func(*Conn)) (*TCPServer, *Registry, string) {
	t.Helper()
	reg := NewRegistry()
	srv := NewTCPServer(reg, opts, h)
	ln, err := ListenTCP(context.Background(), "127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(ln); err != nil {
			t.Errorf("Serve: %v", err)
		}
	}()
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		<-done
	})
	return srv, reg, ln.Addr().String()
}

// echo 是回显处理函数：读到什么写回什么，直到出错。
func echo(c *Conn) { _, _ = io.Copy(c, c) } // 尽力清理：连接断开时 Copy 必然出错，无需处理

// dial 连接服务，测试结束自动关闭。
func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() }) // 尽力清理：测试结束，可能已被用例关闭
	return c
}

// TestServer_Accept 连接被接受并登记：能回显、会话信息正确，客户端断开后会话消失。
func TestServer_Accept(t *testing.T) {
	_, reg, addr := startTCP(t, TCPOptions{Kind: "echo"}, echo)
	c := dial(t, addr)
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("回显 %q %v", buf, err)
	}
	list := reg.List()
	if len(list) != 1 {
		t.Fatalf("会话数 %d", len(list))
	}
	s := list[0]
	cp := c.LocalAddr().(*net.TCPAddr)
	if s.Kind != "echo" || s.Proto != TCP || s.PeerPort != cp.Port || s.PeerIP != "127.0.0.1" || !idPattern.MatchString(s.ID) {
		t.Fatalf("会话信息 %+v", s)
	}
	_ = c.Close() // 尽力清理：触发服务端会话结束
	waitFor(t, "会话注销", func() bool { return reg.Len() == 0 })
}

// TestServer_KickClosesConn 踢人会关闭连接：客户端读到 EOF，会话从登记表消失。
func TestServer_KickClosesConn(t *testing.T) {
	_, reg, addr := startTCP(t, TCPOptions{}, echo)
	c := dial(t, addr)
	waitFor(t, "会话登记", func() bool { return reg.Len() == 1 })
	id := reg.List()[0].ID
	if !reg.Kick(id) {
		t.Fatal("Kick 应返回 true")
	}
	if err := c.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("客户端应读到 EOF，实际 %v", err)
	}
	waitFor(t, "会话注销", func() bool { return reg.Len() == 0 })
}

// TestServer_Concurrent 多个客户端同时连接、收发、断开，配合 -race 检查竞争，最后登记表清空。
func TestServer_Concurrent(t *testing.T) {
	_, reg, addr := startTCP(t, TCPOptions{}, echo)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := net.DialTimeout("tcp", addr, 3*time.Second)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			msg := []byte{byte(i), 1, 2, 3}
			if _, err := c.Write(msg); err != nil {
				t.Error(err)
				return
			}
			got := make([]byte, len(msg))
			if _, err := io.ReadFull(c, got); err != nil || got[0] != byte(i) {
				t.Errorf("回显 %v %v", got, err)
			}
		}()
	}
	wg.Wait()
	waitFor(t, "全部会话注销", func() bool { return reg.Len() == 0 })
}

// TestServer_PeerReset 对端复位（RST）时处理函数收到错误并退出，会话被清理。
func TestServer_PeerReset(t *testing.T) {
	errCh := make(chan error, 1)
	_, reg, addr := startTCP(t, TCPOptions{}, func(c *Conn) {
		_, err := c.Read(make([]byte, 16))
		errCh <- err
	})
	c := dial(t, addr)
	waitFor(t, "会话登记", func() bool { return reg.Len() == 1 })
	if err := c.(*net.TCPConn).SetLinger(0); err != nil {
		t.Fatal(err)
	}
	_ = c.Close() // 尽力清理：linger 为 0 时关闭会发 RST
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("应收到错误")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("处理函数没有退出")
	}
	waitFor(t, "会话注销", func() bool { return reg.Len() == 0 })
}

// TestServer_HalfClose 客户端半关闭（只关写）后，服务端先读到 EOF，仍能把回复写回去，客户端还能收到。
func TestServer_HalfClose(t *testing.T) {
	_, _, addr := startTCP(t, TCPOptions{}, func(c *Conn) {
		data, err := io.ReadAll(c) // 读到 EOF 为止
		if err != nil {
			t.Errorf("读请求：%v", err)
		}
		if _, err := c.Write(append([]byte("got:"), data...)); err != nil {
			t.Errorf("写回复：%v", err)
		}
	})
	c := dial(t, addr)
	if _, err := c.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if err := c.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if err := c.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "got:abc" {
		t.Fatalf("got %q %v", got, err)
	}
}

// TestServer_ConnCloseWrite 服务端 Conn 的半关闭方法可用，对端读到 EOF。
func TestServer_ConnCloseWrite(t *testing.T) {
	_, _, addr := startTCP(t, TCPOptions{}, func(c *Conn) {
		if _, err := c.Write([]byte("bye")); err != nil {
			t.Errorf("写：%v", err)
		}
		if err := c.CloseWrite(); err != nil {
			t.Errorf("半关闭：%v", err)
		}
		_, _ = io.Copy(io.Discard, c) // 尽力清理：等客户端关闭，连接被服务关闭时会返回错误，无需处理
	})
	c := dial(t, addr)
	if err := c.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "bye" {
		t.Fatalf("got %q %v", got, err)
	}
	pa, pb := net.Pipe()
	defer pa.Close()
	defer pb.Close()
	if err := (&Conn{Conn: pa}).CloseWrite(); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("不支持半关闭的连接应返回 ErrUnsupported，实际 %v", err)
	}
}

// TestServer_IdleTimeout 对端一直不发数据，超过空闲超时后读返回超时错误，会话被清理。
func TestServer_IdleTimeout(t *testing.T) {
	errCh := make(chan error, 1)
	_, reg, addr := startTCP(t, TCPOptions{IdleTimeout: 80 * time.Millisecond}, func(c *Conn) {
		_, err := c.Read(make([]byte, 1))
		errCh <- err
	})
	dial(t, addr)
	select {
	case err := <-errCh:
		if !errors.Is(err, os.ErrDeadlineExceeded) || ErrText(err) != "connection timed out" {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("空闲超时没有触发")
	}
	waitFor(t, "会话注销", func() bool { return reg.Len() == 0 })
}

// TestServer_ZeroIdleMeansNoLimit 空闲超时为 0 表示不限制：等一段时间后连接仍然可用。
func TestServer_ZeroIdleMeansNoLimit(t *testing.T) {
	_, _, addr := startTCP(t, TCPOptions{IdleTimeout: 0}, echo)
	c := dial(t, addr)
	time.Sleep(200 * time.Millisecond) // 反向断言：要证明「没有超时」，只能等一段时间看连接是否还活着
	if _, err := c.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := c.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(c, make([]byte, 1)); err != nil {
		t.Fatalf("连接不应被判空闲：%v", err)
	}
}

// TestServer_IdleTimeoutRefreshedByTraffic 对端持续有数据时不会被判空闲；停止发送后才超时。
func TestServer_IdleTimeoutRefreshedByTraffic(t *testing.T) {
	const idle = 150 * time.Millisecond
	var reads atomic.Int32
	errCh := make(chan error, 1)
	_, _, addr := startTCP(t, TCPOptions{IdleTimeout: idle}, func(c *Conn) {
		buf := make([]byte, 1)
		for {
			if _, err := c.Read(buf); err != nil {
				errCh <- err
				return
			}
			reads.Add(1)
		}
	})
	c := dial(t, addr)
	start := time.Now()
	for time.Since(start) < 2*idle { // 持续发送的总时长超过一个空闲超时
		if _, err := c.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(idle / 5)
	}
	select {
	case err := <-errCh:
		t.Fatalf("持续有数据时不应超时：%v（已读 %d 次）", err, reads.Load())
	default:
	}
	select {
	case err := <-errCh:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("停止发送后应当超时")
	}
}

// TestServer_SendTimeout 对端不读数据、发送缓冲写满后，写操作在发送超时后返回超时错误。
func TestServer_SendTimeout(t *testing.T) {
	errCh := make(chan error, 1)
	_, _, addr := startTCP(t, TCPOptions{SendTimeout: 100 * time.Millisecond}, func(c *Conn) {
		chunk := make([]byte, 1<<20)
		for range 4096 { // 最多写 4GB，远超任何系统的套接字缓冲，必然写满
			if _, err := c.Write(chunk); err != nil {
				errCh <- err
				return
			}
		}
		errCh <- nil
	})
	dial(t, addr) // 客户端连上后一直不读
	select {
	case err := <-errCh:
		if !errors.Is(err, os.ErrDeadlineExceeded) || ErrText(err) != "connection timed out" {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("发送超时没有触发")
	}
}

// TestServer_DefaultSendTimeout 发送超时没配置时用 10 秒，和官方版 SEND_TIME_OUT_SEC 一致。
func TestServer_DefaultSendTimeout(t *testing.T) {
	srv := NewTCPServer(NewRegistry(), TCPOptions{}, echo)
	if srv.opts.SendTimeout != 10*time.Second || DefaultSendTimeout != 10*time.Second {
		t.Fatalf("发送超时 = %v", srv.opts.SendTimeout)
	}
}

// TestServer_HandlerPanic 处理函数 panic 只影响这一条连接：会话被清理，服务继续接受新连接。
func TestServer_HandlerPanic(t *testing.T) {
	var first atomic.Bool
	_, reg, addr := startTCP(t, TCPOptions{}, func(c *Conn) {
		if first.CompareAndSwap(false, true) {
			panic("故意的")
		}
		echo(c)
	})
	dial(t, addr)
	waitFor(t, "panic 会话清理", func() bool { return first.Load() && reg.Len() == 0 })
	c := dial(t, addr)
	if _, err := c.Write([]byte("k")); err != nil {
		t.Fatal(err)
	}
	if err := c.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(c, make([]byte, 1)); err != nil {
		t.Fatalf("panic 后服务应继续工作：%v", err)
	}
}

// TestServer_CloseKicksAll 关闭服务会关掉所有连接并等处理函数退出；重复关闭安全；关闭后再 Serve 返回 ErrClosed。
func TestServer_CloseKicksAll(t *testing.T) {
	srv, reg, addr := startTCP(t, TCPOptions{}, echo)
	c := dial(t, addr)
	waitFor(t, "会话登记", func() bool { return reg.Len() == 1 })
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("重复关闭应成功：%v", err)
	}
	if reg.Len() != 0 {
		t.Fatalf("关闭后仍有 %d 个会话", reg.Len())
	}
	if err := c.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatal("客户端应读到错误")
	}
	ln := listenLocal(t)
	if err := srv.Serve(ln); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("关闭后 Serve 应返回 ErrClosed，实际 %v", err)
	}
}

// TestNextBackoff accept 重试等待时间：首次取下限，之后翻倍，封顶 1 秒。
func TestNextBackoff(t *testing.T) {
	d := time.Duration(0)
	var seq []time.Duration
	for range 10 {
		d = nextBackoff(d)
		seq = append(seq, d)
	}
	if seq[0] != 5*time.Millisecond || seq[1] != 10*time.Millisecond || seq[9] != time.Second {
		t.Fatalf("seq = %v", seq)
	}
}

// TestIsTransientAccept 文件描述符用完、连接被取消算临时错误；地址被占用不算。
func TestIsTransientAccept(t *testing.T) {
	if !isTransientAccept(&net.OpError{Op: "accept", Err: os.NewSyscallError("accept", syscall.EMFILE)}) {
		t.Fatal("EMFILE 应算临时错误")
	}
	if isTransientAccept(syscall.EADDRINUSE) || isTransientAccept(errors.New("x")) {
		t.Fatal("不应算临时错误")
	}
}

// TestServer_BuffersSendTimeout 确认聚集写同样受发送截止时间约束，并返回已写入的字节数。
func TestServer_BuffersSendTimeout(t *testing.T) {
	type result struct {
		n   int64
		err error
	}
	ch := make(chan result, 1)
	_, _, addr := startTCP(t, TCPOptions{SendTimeout: 100 * time.Millisecond}, func(c *Conn) {
		data := make([]byte, 1<<20)
		buffers := make(net.Buffers, 64)
		for i := range buffers {
			buffers[i] = data
		}
		n, err := c.WriteBuffers(&buffers)
		ch <- result{n, err}
	})
	dial(t, addr)
	select {
	case r := <-ch:
		if !errors.Is(r.err, os.ErrDeadlineExceeded) || r.n <= 0 || r.n >= 64<<20 {
			t.Fatalf("聚集写超时结果 %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("聚集写没有遵守发送期限")
	}
}
