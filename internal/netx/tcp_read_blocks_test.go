//go:build linux || darwin

package netx

import (
	"bytes"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

// TestTCPBlockReaderDeadlineOwnershipAndEOF 验证真实TCP超时、重试、缓冲独占、数据完整性和EOF行为。
// 允许超长：同一真实连接需连续验证超时解除、独占读取与EOF。
func TestTCPBlockReaderDeadlineOwnershipAndEOF(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	peer, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := NewTCPBlockReader(conn)
	if r == nil {
		t.Fatal("plain TCP has no block reader")
	}
	pool := NewTCPReadBlocks(4 * 1024)
	if err := conn.SetReadDeadline(time.Now().Add(30 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if data, err := r.Read(pool); data != nil || !isBlockReadTimeout(err) {
		t.Fatalf("raw read did not honor deadline: %v / %v", len(data), err)
	}
	if len(pool.free) != 1 {
		t.Fatal("EAGAIN/deadline retained a leased block")
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte{0x56, 0x27, 0xa8, 0x30}, 8192)
	done := make(chan error, 1)
	go func() { _, e := peer.Write(payload); done <- e }()
	var blocks [][]byte
	var count int
	for count < len(payload) {
		b, err := r.Read(pool)
		if err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, b)
		count += len(b)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.Join(blocks, nil), payload) {
		t.Fatal("concurrent held blocks aliased or data lost")
	}
	for _, b := range blocks {
		pool.Release(b)
	}
	if len(pool.free) != min(len(blocks), cap(pool.free)) {
		t.Fatal("unbounded idle buffer cache")
	}
	peer.Close()
	if b, err := r.Read(pool); b != nil || !errors.Is(err, io.EOF) {
		t.Fatalf("EOF behavior: %d %v", len(b), err)
	}
}

// isBlockReadTimeout 识别网络超时错误，供真实连接的读期限断言。
func isBlockReadTimeout(err error) bool { var n net.Error; return errors.As(err, &n) && n.Timeout() }

// TestTCPBlockReaderCloseAndFallback 验证关闭会解除阻塞读取，非裸TCP连接不会启用共享读取。
// 允许超长：关闭及回退的连接生命周期需在同一测试内串联验证。
func TestTCPBlockReaderCloseAndFallback(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if NewTCPBlockReader(a) != nil {
		t.Fatal("wrapped or non-TCP conn cannot use raw path")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	peer, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	pool := NewTCPReadBlocks(4 * 1024)
	r := NewTCPBlockReader(conn)
	done := make(chan error, 1)
	go func() {
		b, e := r.Read(pool)
		if b != nil {
			pool.Release(b)
		}
		done <- e
	}()
	conn.Close()
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("close: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("raw read did not unblock")
	}
}
