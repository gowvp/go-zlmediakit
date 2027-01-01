package traffic

import (
	"strconv"
	"testing"
	"time"
)

// TestRetainedShortSessions 验证短会话关闭后累计、重复关闭和超期淘汰。
// 允许超长：在同一统计周期顺序观察关闭、重连与淘汰。
func TestRetainedShortSessions(t *testing.T) {
	tr := New()
	now := time.Now()
	tr.now = func() time.Time { return now }
	tr.retention = time.Hour
	tr.maxRetained = 2
	key := Key{"v", "a", "s"}
	src := tr.Open(key)
	src.In(123)
	viewer := tr.Open(key)
	viewer.Out(77)
	viewer.Close()
	viewer.Close()
	got := tr.Snapshot()
	if len(got.Data) != 1 || got.Data[0].InboundBytes != 123 || got.Data[0].OutboundBytes != 77 || got.Data[0].ActiveSessions != 1 {
		t.Fatal(got)
	}
	src.Close()
	now = now.Add(time.Minute)
	next := tr.Open(key)
	next.Out(22)
	next.Close()
	got2 := tr.Snapshot()
	if got2.Data[0].Generation != got.Data[0].Generation || got2.Data[0].OutboundBytes != 99 || got2.Data[0].ActiveSessions != 0 {
		t.Fatal(got2)
	}
	now = now.Add(time.Hour)
	if s := tr.Snapshot(); len(s.Data) != 0 || s.Evictions != 1 {
		t.Fatal(s)
	}
	other := tr.Open(key)
	other.In(1)
	other.Close()
	if s := tr.Snapshot(); s.Data[0].Generation == got.Data[0].Generation || s.Epoch != got.Epoch {
		t.Fatal(s)
	}
	if s := New().Snapshot(); s.Epoch == got.Epoch {
		t.Fatal("epoch reused")
	}
}

// BenchmarkTrafficCounter 测量启用统计时每条连接更新入站和出站原子计数的成本。
func BenchmarkTrafficCounter(b *testing.B) {
	tr := New()
	c := tr.Open(Key{"v", "a", "s"})
	defer c.Close()
	b.ReportAllocs()
	for b.Loop() {
		c.In(1200)
		c.Out(1200)
	}
}

// BenchmarkTrafficSnapshot1000 测量一千个流统计快照的时间与分配。
func BenchmarkTrafficSnapshot1000(b *testing.B) {
	tr := New()
	for i := range 1000 {
		c := tr.Open(Key{"v", "a", strconv.Itoa(i)})
		c.In(1200)
		c.Out(1200)
	}
	b.ReportAllocs()
	for b.Loop() {
		if snap := tr.Snapshot(); !snap.Enabled {
			b.Fatal("disabled tracker")
		}
	}
}
