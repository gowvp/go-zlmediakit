package traffic

import (
	"strconv"
	"testing"
	"time"
)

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
func BenchmarkTrafficSnapshot1000(b *testing.B) {
	tr := New()
	for i := range 1000 {
		c := tr.Open(Key{"v", "a", strconv.Itoa(i)})
		c.In(1200)
		c.Out(1200)
	}
	b.ReportAllocs()
	for b.Loop() {
		_ = tr.Snapshot()
	}
}
