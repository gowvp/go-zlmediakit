package rtp

import (
	"reflect"
	"testing"
	"time"
)

// fakeClock 是可以手动拨动的时钟，用来验证「等待超时」这类依赖时间的路径，不靠 sleep。
type fakeClock struct{ t time.Time }

// now 返回当前假时间。
func (c *fakeClock) now() time.Time { return c.t }

// advance 把假时间拨快 d。
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

// newFake 创建起点固定的假时钟。
func newFake() *fakeClock { return &fakeClock{t: time.Unix(1700000000, 0)} }

// collect 返回一个排序器和它输出的序号列表指针。
func collect(clk *fakeClock) (*Sortor[int], *[]uint16) {
	var out []uint16
	s := NewSortor(func(seq uint16, _ int) { out = append(out, seq) }, clk.now)
	return s, &out
}

// TestSortorTimeoutForcesFlush 缺口等待超过 max_buffer_ms 后，下一个乱序包会触发强制输出，跳过缺口。
func TestSortorTimeoutForcesFlush(t *testing.T) {
	clk := newFake()
	s, out := collect(clk)
	s.Input(10, 0)
	s.Input(12, 0)
	if want := []uint16{10}; !reflect.DeepEqual(*out, want) {
		t.Fatalf("缺口期间只应输出 10：%v", *out)
	}
	clk.advance(1001 * time.Millisecond)
	s.Input(13, 0)
	if want := []uint16{10, 12, 13}; !reflect.DeepEqual(*out, want) {
		t.Fatalf("超时后应跳过 11 输出 12、13：%v", *out)
	}
}

// TestSortorNoTimeoutWithinWindow 等待没超过 max_buffer_ms 时缺口继续等待。
func TestSortorNoTimeoutWithinWindow(t *testing.T) {
	clk := newFake()
	s, out := collect(clk)
	s.Input(10, 0)
	s.Input(12, 0)
	clk.advance(1000 * time.Millisecond)
	s.Input(13, 0)
	if want := []uint16{10}; !reflect.DeepEqual(*out, want) {
		t.Fatalf("恰好 1000ms 不算超时：%v", *out)
	}
	if s.JitterSize() != 2 {
		t.Fatalf("缓存应有 12、13：%d", s.JitterSize())
	}
}

// TestSortorRollbackTimeout 序号回退的包等得太久，也认为发送端重置了序号。
func TestSortorRollbackTimeout(t *testing.T) {
	clk := newFake()
	s, out := collect(clk)
	for _, q := range []uint16{1000, 1001, 1002} {
		s.Input(q, 0)
	}
	s.Input(900, 0)
	if want := []uint16{1000, 1001, 1002}; !reflect.DeepEqual(*out, want) {
		t.Fatalf("回退的包先放进预丢弃表：%v", *out)
	}
	clk.advance(1001 * time.Millisecond)
	s.Input(901, 0)
	if want := []uint16{1000, 1001, 1002, 900}; !reflect.DeepEqual(*out, want) {
		t.Fatalf("超时后以回退的包作为新起点：%v", *out)
	}
	s.Input(902, 0)
	s.Flush()
	if want := []uint16{1000, 1001, 1002, 900, 901, 902}; !reflect.DeepEqual(*out, want) {
		t.Fatalf("新序号的包应继续输出：%v", *out)
	}
}

// TestSortorDuplicateKeepsFirst 缓存里同一个序号重复到达时保留先到的那个，和官方 map 的 emplace 一致。
func TestSortorDuplicateKeepsFirst(t *testing.T) {
	var vals []int
	s := NewSortor(func(_ uint16, v int) { vals = append(vals, v) }, newFake().now)
	s.Input(1, 100)
	s.Input(3, 1)
	s.Input(3, 2)
	s.Input(2, 200)
	if want := []int{100, 200, 1}; !reflect.DeepEqual(vals, want) {
		t.Fatalf("重复的序号 3 应保留先到的 1：%v", vals)
	}
}

// TestSortorClearRestarts Clear 之后下一个包重新作为起点，已缓存的包被丢弃。
func TestSortorClearRestarts(t *testing.T) {
	s, out := collect(newFake())
	s.Input(10, 0)
	s.Input(12, 0)
	s.Clear()
	if s.JitterSize() != 0 {
		t.Fatalf("Clear 后缓存应为空：%d", s.JitterSize())
	}
	s.Input(500, 0)
	s.Flush()
	if want := []uint16{10, 500}; !reflect.DeepEqual(*out, want) {
		t.Fatalf("Clear 丢掉 12，500 作为新起点：%v", *out)
	}
}

// TestSortorFlushEmpty 缓存为空时 Flush 什么也不做。
func TestSortorFlushEmpty(t *testing.T) {
	s, out := collect(newFake())
	s.Flush()
	if len(*out) != 0 {
		t.Fatalf("空缓存不应输出：%v", *out)
	}
}

// TestSortorHugeDistanceParams 窗口参数大到超过序号范围（64 位无符号运算回绕）时不 panic，也不误判回环。
func TestSortorHugeDistanceParams(t *testing.T) {
	s, out := collect(newFake())
	s.SetParams(1<<40, 1<<40, 1<<40)
	for _, q := range []uint16{100, 101, 99, 102} {
		s.Input(q, 0)
	}
	s.Flush()
	if len(*out) == 0 {
		t.Fatal("应当有输出")
	}
}
