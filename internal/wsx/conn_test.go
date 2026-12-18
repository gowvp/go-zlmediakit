package wsx

import (
	"bytes"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// serverOnly 只要服务端一侧的 Conn；客户端一侧保持连接，测试结束时关闭。
func serverOnly(t *testing.T) *Conn {
	t.Helper()
	srv, cli := pair(t)
	t.Cleanup(func() { _ = cli.Close() }) // 尽力清理：测试结束关闭客户端一侧
	return srv
}

// readAll 读到连接结束为止，读错误让用例失败。
func readAll(t *testing.T, r io.Reader) []byte {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("读到结束前出错: %v", err)
	}
	return b
}

// pair 建立一对回环 TCP 连接：服务端一侧包成 Conn，客户端一侧是裸连接（可以半关闭、可以发 RST）。
func pair(t *testing.T) (*Conn, *net.TCPConn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type accepted struct {
		c   net.Conn
		err error
	}
	ch := make(chan accepted, 1)
	go func() {
		c, err := ln.Accept()
		ch <- accepted{c, err}
	}()
	cli, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	a := <-ch
	if a.err != nil {
		t.Fatal(a.err)
	}
	srv := newConn(a.c, a.c)
	t.Cleanup(func() { _ = srv.Close(); _ = cli.Close() }) // 尽力清理：测试结束关闭两端
	return srv, cli.(*net.TCPConn)
}

// clientFrame 按客户端规则（带掩码）编码一个帧。
func clientFrame(op byte, fin bool, payload []byte) []byte {
	mask := [4]byte{0x11, 0x22, 0x33, 0x44}
	out := AppendHeader(nil, Header{Fin: fin, Opcode: op, Len: uint64(len(payload)), Masked: true, Mask: mask})
	for i, b := range payload {
		out = append(out, b^mask[i%4])
	}
	return out
}

// readFrame 从连接读一个完整的服务端帧（不掩码）。
func readFrame(t *testing.T, r io.Reader) (Header, []byte) {
	t.Helper()
	h, err := ReadHeader(r)
	if err != nil {
		t.Fatalf("ReadHeader: %v", err)
	}
	buf := make([]byte, h.Len)
	if _, err := io.ReadFull(r, buf); err != nil {
		t.Fatalf("读负载: %v", err)
	}
	return h, buf
}

// setDeadline 给客户端连接设一个总的读写期限，只让失败的用例不挂死。
func setDeadline(t *testing.T, c net.Conn) {
	t.Helper()
	if err := c.SetDeadline(time.Now().Add(waitTimeout)); err != nil {
		t.Fatal(err)
	}
}

// serveAsync 在后台运行 Serve，返回接收结果的 channel。
func serveAsync(c *Conn) <-chan error {
	ch := make(chan error, 1)
	go func() { ch <- c.Serve() }()
	return ch
}

// waitServe 等待 Serve 返回，超时让用例失败。
func waitServe(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(waitTimeout):
		t.Fatal("Serve 没有返回")
	}
	return nil
}

// TestConn_WriteBinary 二进制帧：FIN=1、不掩码、负载原样。
func TestConn_WriteBinary(t *testing.T) {
	srv, cli := pair(t)
	setDeadline(t, cli)
	if err := srv.WriteBinary([]byte("flv-data")); err != nil {
		t.Fatal(err)
	}
	h, p := readFrame(t, cli)
	if !h.Fin || h.Opcode != OpBinary || h.Masked || h.Reserved != 0 || string(p) != "flv-data" {
		t.Fatalf("h=%+v p=%q", h, p)
	}
}

// TestConn_WriteBinaryEmptyAndHuge 空负载只有帧头；64KB 和 1MB 的负载完整送达。
func TestConn_WriteBinaryEmptyAndHuge(t *testing.T) {
	srv, cli := pair(t)
	setDeadline(t, cli)
	sizes := []int{0, 64 * 1024, 1 << 20}
	go func() {
		for _, n := range sizes {
			if err := srv.WriteBinary(bytes.Repeat([]byte{byte(n >> 10)}, n)); err != nil {
				t.Errorf("WriteBinary(%d): %v", n, err)
				return
			}
		}
	}()
	for _, n := range sizes {
		h, p := readFrame(t, cli)
		if int(h.Len) != n || len(p) != n || (n > 0 && p[n-1] != byte(n>>10)) {
			t.Fatalf("size %d: h=%+v len=%d", n, h, len(p))
		}
	}
}

// TestConn_WriteClose CLOSE 帧：两字节大端状态码加原因文字，和官方版直播连接上的错误响应一致。
func TestConn_WriteClose(t *testing.T) {
	srv, cli := pair(t)
	setDeadline(t, cli)
	if err := srv.WriteClose(404, "unknown reason"); err != nil {
		t.Fatal(err)
	}
	h, p := readFrame(t, cli)
	want := append([]byte{0x01, 0x94}, "unknown reason"...)
	if h.Opcode != OpClose || !h.Fin || h.Masked || !bytes.Equal(p, want) {
		t.Fatalf("h=%+v p=% x", h, p)
	}
}

// TestConn_CloseIdempotent 重复 Close 只有第一次真正关闭；之后的写入返回 ErrConnClosed。
func TestConn_CloseIdempotent(t *testing.T) {
	srv := serverOnly(t)
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("第二次 Close 应返回 nil，got %v", err)
	}
}

// TestConn_WriteAfterClose 关闭后写入返回 ErrConnClosed，不 panic。
func TestConn_WriteAfterClose(t *testing.T) {
	srv := serverOnly(t)
	_ = srv.Close() // 尽力清理：这里要的是关闭之后的状态
	if err := srv.WriteBinary([]byte("x")); !errors.Is(err, ErrConnClosed) {
		t.Fatalf("got %v", err)
	}
	if err := srv.WriteClose(1000, ""); !errors.Is(err, ErrConnClosed) {
		t.Fatalf("got %v", err)
	}
}

// TestConn_ConcurrentWrites 多个 goroutine 同时写，帧不会交错：每帧的负载内容一致（配合 -race）。
func TestConn_ConcurrentWrites(t *testing.T) {
	srv, cli := pair(t)
	setDeadline(t, cli)
	const writers, perWriter = 8, 100
	var wg sync.WaitGroup
	for id := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			payload := bytes.Repeat([]byte{byte(id + 1)}, 1000+id*500)
			for range perWriter {
				if err := srv.WriteBinary(payload); err != nil {
					t.Errorf("writer %d: %v", id, err)
					return
				}
			}
		}()
	}
	for range writers * perWriter {
		_, p := readFrame(t, cli)
		if len(p) == 0 || len(bytes.Trim(p, string(p[:1]))) != 0 {
			t.Fatalf("帧内容被交错：% x...", p[:8])
		}
	}
	wg.Wait()
}

// TestConn_WriteToBrokenPeer 对端已经断开时，持续写入最终会返回错误，不会卡住。
func TestConn_WriteToBrokenPeer(t *testing.T) {
	srv, cli := pair(t)
	if err := cli.SetLinger(0); err != nil {
		t.Fatal(err)
	}
	_ = cli.Close() // 尽力清理：这里就是要制造对端断开
	data := make([]byte, 64*1024)
	done := make(chan error, 1)
	go func() {
		for range 10000 {
			if err := srv.WriteBinary(data); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("对端断开后写入应当失败")
		}
	case <-time.After(waitTimeout):
		t.Fatal("写入卡住")
	}
}

// TestServe_ClosesAndEchoesEmptyClose 收到 CLOSE 帧：回一个空负载的 CLOSE 帧（不带状态码），断开连接，Serve 返回 ErrPeerClosed。
func TestServe_ClosesAndEchoesEmptyClose(t *testing.T) {
	srv, cli := pair(t)
	setDeadline(t, cli)
	res := serveAsync(srv)
	if _, err := cli.Write(clientFrame(OpClose, true, []byte{0x03, 0xe8, 'b', 'y', 'e'})); err != nil {
		t.Fatal(err)
	}
	if err := waitServe(t, res); !errors.Is(err, ErrPeerClosed) {
		t.Fatalf("Serve=%v", err)
	}
	got, err := io.ReadAll(cli)
	if err != nil || !bytes.Equal(got, []byte{0x88, 0x00}) {
		t.Fatalf("got % x err=%v", got, err)
	}
}

// TestServe_IgnoresEverythingExceptClose 除 CLOSE 外的帧一律忽略，不回应（包括 PING 不回 PONG）；
// RSV 置位、保留操作码、不带掩码、分片都不会让连接出错。
func TestServe_IgnoresEverythingExceptClose(t *testing.T) {
	srv, cli := pair(t)
	setDeadline(t, cli)
	res := serveAsync(srv)
	var out []byte
	out = append(out, clientFrame(OpPing, true, []byte("ping"))...)
	out = append(out, clientFrame(OpPong, true, nil)...)
	out = append(out, clientFrame(OpText, false, []byte("par"))...)
	out = append(out, clientFrame(OpContinuation, true, []byte("t"))...)
	out = append(out, clientFrame(OpBinary, true, bytes.Repeat([]byte{7}, 300))...)
	out = append(out, clientFrame(0x3, true, []byte("reserved"))...)
	out = append(out, AppendHeader(nil, Header{Fin: true, Opcode: OpBinary, Len: 2})...) // 不带掩码的帧
	out = append(out, 'h', 'i')
	out = append(out, 0x92, 0x00) // RSV1 置位
	out = append(out, clientFrame(OpClose, true, nil)...)
	if _, err := cli.Write(out); err != nil {
		t.Fatal(err)
	}
	if err := waitServe(t, res); !errors.Is(err, ErrPeerClosed) {
		t.Fatalf("Serve=%v", err)
	}
	if got := readAll(t, cli); !bytes.Equal(got, []byte{0x88, 0x00}) {
		t.Fatalf("只应收到一个空 CLOSE，got % x", got)
	}
}

// TestServe_Payload64KB 一次 64KB 的帧被整体丢弃，之后的帧照常解析（用 7 字节一块发送，覆盖跨读取边界）。
func TestServe_Payload64KB(t *testing.T) {
	srv, cli := pair(t)
	setDeadline(t, cli)
	res := serveAsync(srv)
	frame := append(clientFrame(OpBinary, true, bytes.Repeat([]byte{0xab}, 64*1024)), clientFrame(OpClose, true, nil)...)
	for len(frame) > 0 {
		n := min(7, len(frame))
		if _, err := cli.Write(frame[:n]); err != nil {
			t.Fatal(err)
		}
		frame = frame[n:]
	}
	if err := waitServe(t, res); !errors.Is(err, ErrPeerClosed) {
		t.Fatalf("Serve=%v", err)
	}
}

// TestServe_1000Frames 连续 1000 帧长短不一的数据后接 CLOSE，全部消化。
func TestServe_1000Frames(t *testing.T) {
	srv, cli := pair(t)
	setDeadline(t, cli)
	res := serveAsync(srv)
	var out []byte
	for i := range 1000 {
		out = append(out, clientFrame(OpBinary, true, bytes.Repeat([]byte{byte(i)}, i%300))...)
	}
	out = append(out, clientFrame(OpClose, true, nil)...)
	if _, err := cli.Write(out); err != nil {
		t.Fatal(err)
	}
	if err := waitServe(t, res); !errors.Is(err, ErrPeerClosed) {
		t.Fatalf("Serve=%v", err)
	}
}

// TestServe_CloseTwiceOnlyFirstCounts 连发两个 CLOSE，只处理第一个：只回一个 CLOSE。
// 用内存管道而不是 TCP：服务端关闭时还有没读完的数据，TCP 会发 RST，可能吞掉客户端还没读走的回应。
func TestServe_CloseTwiceOnlyFirstCounts(t *testing.T) {
	cliEnd, srvEnd := net.Pipe()
	defer cliEnd.Close()
	two := append(clientFrame(OpClose, true, nil), clientFrame(OpClose, true, nil)...)
	srv := newConn(srvEnd, bytes.NewReader(two))
	got := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(cliEnd) // 尽力清理：服务端关闭管道时结束读取，错误对断言没有意义
		got <- b
	}()
	if err := waitServe(t, serveAsync(srv)); !errors.Is(err, ErrPeerClosed) {
		t.Fatalf("Serve=%v", err)
	}
	select {
	case b := <-got:
		if !bytes.Equal(b, []byte{0x88, 0x00}) {
			t.Fatalf("got % x", b)
		}
	case <-time.After(waitTimeout):
		t.Fatal("等待回应超时")
	}
}

// TestServe_HalfClose 客户端只关闭写方向：Serve 在帧边界上返回 io.EOF，服务端仍然可以继续往客户端写。
func TestServe_HalfClose(t *testing.T) {
	srv, cli := pair(t)
	setDeadline(t, cli)
	res := serveAsync(srv)
	if _, err := cli.Write(clientFrame(OpBinary, true, []byte("x"))); err != nil {
		t.Fatal(err)
	}
	if err := cli.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if err := waitServe(t, res); !errors.Is(err, io.EOF) {
		t.Fatalf("Serve=%v", err)
	}
	if err := srv.WriteBinary([]byte("still")); err != nil {
		t.Fatal(err)
	}
	if _, p := readFrame(t, cli); string(p) != "still" {
		t.Fatalf("p=%q", p)
	}
}

// TestServe_TruncatedPayload 负载没发完就断开：返回 io.ErrUnexpectedEOF。
func TestServe_TruncatedPayload(t *testing.T) {
	srv, cli := pair(t)
	setDeadline(t, cli)
	res := serveAsync(srv)
	frame := clientFrame(OpBinary, true, bytes.Repeat([]byte{1}, 100))
	if _, err := cli.Write(frame[:30]); err != nil {
		t.Fatal(err)
	}
	if err := cli.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if err := waitServe(t, res); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Serve=%v", err)
	}
}

// TestServe_PeerResets 对端直接复位连接：Serve 返回非空错误并退出。
func TestServe_PeerResets(t *testing.T) {
	srv, cli := pair(t)
	res := serveAsync(srv)
	if err := cli.SetLinger(0); err != nil {
		t.Fatal(err)
	}
	_ = cli.Close() // 尽力清理：这里就是要制造 RST
	if err := waitServe(t, res); err == nil {
		t.Fatal("应返回错误")
	}
}
