package rtmp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// TestAdaptiveReadBuffer verifies actual reads grow to64KiB on full chunks and
// shrink to4KiB after sustained small input; previously delivered slices are not reused.
// TestAdaptiveReadBuffer 验证自适应读取增长、缩小、独占旧数据与连接EOF。
// 允许超长：各档增长、收缩、旧数据独占和EOF需要同一条连接顺序验证。
func TestAdaptiveReadBuffer(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &session{conn: &netx.Conn{Conn: a}, ctx: ctx, reads: make(chan readResult)}
	done := make(chan struct{})
	go func() { defer close(done); s.readLoop() }()
	get := func() readResult {
		select {
		case r := <-s.reads:
			return r
		case <-time.After(time.Second):
			t.Fatal("readLoop超时")
			return readResult{}
		}
	}
	payload := make([]byte, 4*1024+8*1024+16*1024+32*1024+64*1024)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	writeDone := make(chan error, 1)
	go func() { _, err := b.Write(payload); writeDone <- err }()
	var retained [][]byte
	offset := 0
	for _, size := range []int{4 * 1024, 8 * 1024, 16 * 1024, 32 * 1024, 64 * 1024} {
		r := get()
		if r.err != nil || len(r.data) != size || cap(r.data) != size || !bytes.Equal(r.data, payload[offset:offset+size]) {
			t.Fatalf("高速read尺寸/内容错误：%d/%d %v", len(r.data), cap(r.data), r.err)
		}
		retained = append(retained, r.data)
		offset += size
	}
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{64 * 1024, 32 * 1024, 16 * 1024, 8 * 1024, 4 * 1024} {
		for range smallReadWindow {
			want := bytes.Repeat([]byte{0xd3}, 1024)
			go func() { _, err := b.Write(want); writeDone <- err }()
			r := get()
			if r.err != nil || cap(r.data) != size || !bytes.Equal(r.data, want) {
				t.Fatalf("小包read尺寸/内容错误：%d want %d", cap(r.data), size)
			}
			if err := <-writeDone; err != nil {
				t.Fatal(err)
			}
		}
	}
	offset = 0
	for _, v := range retained {
		if !bytes.Equal(v, payload[offset:offset+len(v)]) {
			t.Fatal("已经交给解析器的旧缓冲被覆盖")
		}
		offset += len(v)
	}
	_ = b.Close() // 尽力清理：关闭测试连接，可能已经关闭
	if r := get(); !errors.Is(r.err, io.EOF) {
		t.Fatalf("close error %v", r.err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("readLoop未退出")
	}
}
