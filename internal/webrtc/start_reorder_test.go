package webrtc

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

// testRTP 构造只有 RTP 头的最小报文，序号写在第 2、3 字节。
func testRTP(seq uint16) []byte {
	return []byte{0x80, 96, byte(seq >> 8), byte(seq), 0, 0, 0, 0, 0, 0, 0, 1}
}

// collector 记录放出的序号，并让测试用通道等待放出完成，不用固定睡眠。
type collector struct {
	mu   sync.Mutex
	seqs []uint16
	ch   chan struct{}
}

// newCollector 创建收集器，ch 每放出一个包就通知一次。
func newCollector() *collector { return &collector{ch: make(chan struct{}, 1024)} }

// send 记录一个放出的包。
func (c *collector) send(raw []byte) error {
	seq := rtpSeq(raw)
	c.mu.Lock()
	c.seqs = append(c.seqs, seq)
	c.mu.Unlock()
	c.ch <- struct{}{}
	return nil
}

// wait 等到至少放出 n 个包，超时视为失败。
func (c *collector) wait(t *testing.T, n int) []uint16 {
	t.Helper()
	for range n {
		select {
		case <-c.ch:
		case <-time.After(5 * time.Second):
			t.Fatal("等待放出超时")
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]uint16(nil), c.seqs...)
}

// TestStartReorderSortsFirstBurst 窗口内乱序到达的首批包按序号放出，之后的包直接透传。
func TestStartReorderSortsFirstBurst(t *testing.T) {
	c := newCollector()
	r := newStartReorder(c.send, func(err error) { t.Error(err) })
	defer r.Close()
	for _, seq := range []uint16{2, 3, 1, 5, 4} {
		if err := r.Input(testRTP(seq)); err != nil {
			t.Fatal(err)
		}
	}
	got := c.wait(t, 5)
	if want := []uint16{1, 2, 3, 4, 5}; !equalSeqs(got, want) {
		t.Fatalf("放出顺序 = %v，期望 %v", got, want)
	}
	if err := r.Input(testRTP(7)); err != nil {
		t.Fatal(err)
	}
	if got := c.wait(t, 1); got[len(got)-1] != 7 {
		t.Fatalf("窗口之后应直接透传，得到 %v", got)
	}
}

// TestStartReorderWraparound 首批包跨序号回环时按回环后的先后排序。
func TestStartReorderWraparound(t *testing.T) {
	c := newCollector()
	r := newStartReorder(c.send, func(err error) { t.Error(err) })
	defer r.Close()
	for _, seq := range []uint16{0, 0xFFFF, 1, 0xFFFE} {
		if err := r.Input(testRTP(seq)); err != nil {
			t.Fatal(err)
		}
	}
	got := c.wait(t, 4)
	if want := []uint16{0xFFFE, 0xFFFF, 0, 1}; !equalSeqs(got, want) {
		t.Fatalf("放出顺序 = %v，期望 %v", got, want)
	}
}

// TestStartReorderFlushAtLimit 攒满上限就立刻放出，不等窗口结束。
func TestStartReorderFlushAtLimit(t *testing.T) {
	c := newCollector()
	r := newStartReorder(c.send, func(err error) { t.Error(err) })
	defer r.Close()
	for i := range maxStartReorderPackets {
		if err := r.Input(testRTP(uint16(i))); err != nil {
			t.Fatal(err)
		}
	}
	c.mu.Lock()
	n := len(c.seqs)
	c.mu.Unlock()
	if n != maxStartReorderPackets {
		t.Fatalf("攒满后已放出 %d 个，期望 %d", n, maxStartReorderPackets)
	}
}

// TestStartReorderShortPacket 太短没有序号的报文不会 panic，原样放出交给下游校验。
func TestStartReorderShortPacket(t *testing.T) {
	c := newCollector()
	r := newStartReorder(c.send, func(err error) { t.Error(err) })
	defer r.Close()
	if err := r.Input([]byte{1}); err != nil {
		t.Fatal(err)
	}
	c.wait(t, 1)
}

// TestStartReorderTimerError 定时放出时下游报错，交给 fail 处理；放出后的报错由 Input 返回。
func TestStartReorderTimerError(t *testing.T) {
	boom := errors.New("无效报文")
	failed := make(chan error, 1)
	r := newStartReorder(func([]byte) error { return boom }, func(err error) { failed <- err })
	defer r.Close()
	if err := r.Input(testRTP(1)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-failed:
		if !errors.Is(err, boom) {
			t.Fatalf("fail 收到 %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("等待 fail 超时")
	}
	if err := r.Input(testRTP(2)); !errors.Is(err, boom) {
		t.Fatalf("透传阶段的错误 = %v", err)
	}
}

// TestStartReorderClose 关闭后丢弃已攒的包并转为透传状态，后续窗口定时器即使触发也不会再放出。
func TestStartReorderClose(t *testing.T) {
	c := newCollector()
	r := newStartReorder(c.send, func(error) {})
	if err := r.Input(testRTP(1)); err != nil {
		t.Fatal(err)
	}
	r.Close()
	r.onTimer() // 模拟关闭瞬间定时器已经触发的情况
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.seqs) != 0 {
		t.Fatalf("关闭后仍放出 %v", c.seqs)
	}
}

// equalSeqs 比较两个序号列表是否相同。
func equalSeqs(a, b []uint16) bool { return slices.Equal(a, b) }
