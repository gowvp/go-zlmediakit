package netx

import (
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/loadgroup"
)

// listenTracked 在本机随机端口上监听，用分组池包装后返回包装后的监听器，监听地址用 ln.Addr() 取。
func listenTracked(t *testing.T, pool *loadgroup.Pool) net.Listener {
	t.Helper()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := TrackListener(raw, pool, nil)
	t.Cleanup(func() { _ = ln.Close() }) // 尽力清理：用例可能已经关闭了监听器
	return ln
}

// acceptInto 在后台接受连接并交给 out，监听器关闭后退出；接受后不读写，由用例决定什么时候关。
func acceptInto(ln net.Listener, out chan<- net.Conn) {
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			out <- c
		}
	}()
}

// TestTrackListener_nilPool 覆盖：没有分组池时原样返回监听器，不做任何包装。
func TestTrackListener_nilPool(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close() // 尽力清理：测试结束
	if got := TrackListener(raw, nil, nil); got != raw {
		t.Fatalf("pool 为 nil 时应原样返回监听器，得到 %T", got)
	}
}

// TestTrackListener_listenerAndConns 覆盖：监听器在每个分组各登记 1 个描述符，每条连接只登记在一个分组里且各组均匀；
// 连接关闭后回落，监听器关闭后全部撤销。
func TestTrackListener_listenerAndConns(t *testing.T) {
	pool := loadgroup.NewPool(2, loadgroup.EventPollerPrefix)
	base := fdTotal(pool) // 每个分组自带 1 个
	ln := listenTracked(t, pool)
	if got := fdTotal(pool); got != base+2 {
		t.Fatalf("监听器登记后总数 = %d，应为 %d（每个分组各 1）", got, base+2)
	}
	accepted := make(chan net.Conn, 8)
	acceptInto(ln, accepted)
	var servers []net.Conn
	for range 6 {
		dial(t, ln.Addr().String())
		servers = append(servers, <-accepted)
	}
	if got := fdTotal(pool); got != base+2+6 {
		t.Fatalf("6 条连接登记后总数 = %d，应为 %d", got, base+2+6)
	}
	for _, s := range pool.Snapshot() {
		if s.FdCount != 1+1+3 { // 唤醒管道 + 监听 + 平均每组 3 条连接
			t.Fatalf("%s 的 fd_count = %d，6 条连接应当均匀分到 2 个分组（每组 3）", s.Name, s.FdCount)
		}
	}
	for _, c := range servers {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if got := fdTotal(pool); got != base+2 {
		t.Fatalf("连接关闭后总数 = %d，应回落到 %d", got, base+2)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if got := fdTotal(pool); got != base {
		t.Fatalf("监听器关闭后总数 = %d，应回落到 %d", got, base)
	}
}

// TestTrackListener_doubleClose 覆盖：连接和监听器重复关闭只撤销一次登记，不会把计数减多。
func TestTrackListener_doubleClose(t *testing.T) {
	pool := loadgroup.NewPool(2, loadgroup.EventPollerPrefix)
	base := fdTotal(pool)
	ln := listenTracked(t, pool)
	accepted := make(chan net.Conn, 2)
	acceptInto(ln, accepted)
	dial(t, ln.Addr().String())
	dial(t, ln.Addr().String())
	first, second := <-accepted, <-accepted
	if got := fdTotal(pool); got != base+2+2 {
		t.Fatalf("总数 = %d，应为 %d", got, base+4)
	}
	_ = first.Close() // 尽力清理：第一次关闭，真正撤销登记
	_ = first.Close() // 尽力清理：重复关闭连接层会报错，这里只验证登记不再减
	if got := fdTotal(pool); got != base+2+1 {
		t.Fatalf("同一条连接关两次后总数 = %d，应为 %d（只撤销一条）", got, base+3)
	}
	_ = ln.Close() // 尽力清理：第一次关闭监听器
	_ = ln.Close() // 尽力清理：重复关闭监听器，只验证登记不再减
	if got := fdTotal(pool); got != base+1 {
		t.Fatalf("监听器关两次后总数 = %d，应为 %d（只剩一条连接）", got, base+1)
	}
	_ = second.Close() // 尽力清理：关掉最后一条连接
	if got := fdTotal(pool); got != base {
		t.Fatalf("全部关闭后总数 = %d，应为 %d", got, base)
	}
}

// TestTrackListener_acceptError 覆盖：Accept 因监听器关闭而出错时，不留下任何多余的登记。
func TestTrackListener_acceptError(t *testing.T) {
	pool := loadgroup.NewPool(3, loadgroup.EventPollerPrefix)
	base := fdTotal(pool)
	ln := listenTracked(t, pool)
	errCh := make(chan error, 1)
	go func() {
		_, err := ln.Accept()
		errCh <- err
	}()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-errCh; err == nil {
		t.Fatal("监听器关闭后 Accept 应该返回错误")
	}
	if got := fdTotal(pool); got != base {
		t.Fatalf("Accept 出错后总数 = %d，应为 %d", got, base)
	}
}

// TestTrackListener_concurrent 覆盖：多个客户端同时建连、收发、断开，登记数最终回到只剩监听器（配合 -race）。
func TestTrackListener_concurrent(t *testing.T) {
	pool := loadgroup.NewPool(4, loadgroup.EventPollerPrefix)
	base := fdTotal(pool)
	ln := listenTracked(t, pool)
	addr := ln.Addr().String()
	const clientCount = 40
	var accepted atomic.Int64 // 服务端已经接受的连接数，用来确认 40 条都到过服务端
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			go func() {
				_, _ = io.Copy(io.Discard, c) // 尽力清理：客户端断开时读到 EOF 即结束
				_ = c.Close()                 // 尽力清理：对端已断开
			}()
		}
	}()
	var clients sync.WaitGroup
	for range clientCount {
		clients.Add(1)
		go func() {
			defer clients.Done()
			c, err := net.Dial("tcp", addr)
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = c.Write([]byte("x")) // 尽力清理：只为让服务端读到一点数据
			_ = c.Close()               // 尽力清理：客户端主动断开
		}()
	}
	clients.Wait()
	waitFor(t, "40 条连接都到过服务端并且全部撤销，只剩监听器", func() bool {
		return accepted.Load() == clientCount && fdTotal(pool) == base+4
	})
}

// TestTrackListener_keepsTCPFeatures 覆盖：接受到的 TCP 连接仍然带 ReadFrom（文件下载靠它走零拷贝）和 CloseWrite（半关闭），
// 并且 ReadFrom 真的能把数据送到对端。
func TestTrackListener_keepsTCPFeatures(t *testing.T) {
	pool := loadgroup.NewPool(1, loadgroup.EventPollerPrefix)
	ln := listenTracked(t, pool)
	accepted := make(chan net.Conn, 1)
	acceptInto(ln, accepted)
	client := dial(t, ln.Addr().String())
	server := <-accepted
	rf, ok := server.(io.ReaderFrom)
	if !ok {
		t.Fatalf("接受到的连接 %T 应该实现 io.ReaderFrom", server)
	}
	cw, ok := server.(interface{ CloseWrite() error })
	if !ok {
		t.Fatalf("接受到的连接 %T 应该实现 CloseWrite", server)
	}
	if n, err := rf.ReadFrom(strings.NewReader("hello")); err != nil || n != 5 {
		t.Fatalf("ReadFrom = %d, %v", n, err)
	}
	if err := cw.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(client)
	if err != nil || string(got) != "hello" {
		t.Fatalf("客户端收到 %q, %v", got, err)
	}
	_ = server.Close() // 尽力清理：测试结束
}

// pipeListener 是测试用的监听器，每次 Accept 返回内存管道的一端，用来模拟不是 TCP 的连接。
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

// Accept 返回下一条管道连接，监听器关闭后返回错误。
func (p *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}

// Close 关闭监听器，可以重复调用。
func (p *pipeListener) Close() error {
	p.once.Do(func() { close(p.done) })
	return nil
}

// Addr 返回一个固定的假地址。
func (p *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// TestTrackListener_nonTCPConn 覆盖：不是 TCP 的连接也能登记和撤销，数据照常收发。
func TestTrackListener_nonTCPConn(t *testing.T) {
	pool := loadgroup.NewPool(2, loadgroup.EventPollerPrefix)
	base := fdTotal(pool)
	pl := &pipeListener{conns: make(chan net.Conn, 1), done: make(chan struct{})}
	ln := TrackListener(pl, pool, nil)
	defer ln.Close() // 尽力清理：测试结束
	clientEnd, serverEnd := net.Pipe()
	defer clientEnd.Close() // 尽力清理：测试结束
	pl.conns <- serverEnd
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if got := fdTotal(pool); got != base+2+1 {
		t.Fatalf("登记后总数 = %d，应为 %d", got, base+3)
	}
	go func() { _, _ = clientEnd.Write([]byte("ping")) }() // 尽力清理：管道写失败时下面的读会报错
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("读到 %q, %v", buf, err)
	}
	_ = c.Close() // 尽力清理：第一次关闭，真正撤销登记
	_ = c.Close() // 尽力清理：重复关闭，只验证登记不再减
	if got := fdTotal(pool); got != base+2 {
		t.Fatalf("关闭后总数 = %d，应为 %d", got, base+2)
	}
}
