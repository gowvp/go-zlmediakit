package stat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// counterOf 按名字取计数器，取不到直接让用例失败。
func counterOf(t *testing.T, r *Registry, name string) *Counter {
	t.Helper()
	c, ok := r.Counter(name)
	if !ok {
		t.Fatalf("计数器 %s 不存在", name)
	}
	return c
}

// TestRegistry_NamesMatchOfficial 键集合和官方版 getStatistic 的 data 字段逐个相同（来自对照台录下的金样）。
func TestRegistry_NamesMatchOfficial(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(golden.Root(), "testdata", "golden", "conformance", "TestEnv_getStatistic.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Observations []struct {
			Response struct {
				BodyText string `json:"body_text"`
			} `json:"response"`
		} `json:"observations"`
	}
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(g.Observations[0].Response.BodyText), &body); err != nil {
		t.Fatal(err)
	}
	var want []string
	for k := range body.Data {
		want = append(want, k)
	}
	got := NewRegistry().Names()
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("键集合不一致\ngot  %v\nwant %v", got, want)
	}
	if len(got) != 16 {
		t.Fatalf("应有 16 个键，got %d", len(got))
	}
}

// TestRegistry_UnknownName 不存在的计数器名返回 false。
func TestRegistry_UnknownName(t *testing.T) {
	r := NewRegistry()
	for _, name := range []string{"", "mediasource", "NoSuch", " MediaSource"} {
		if c, ok := r.Counter(name); ok || c != nil {
			t.Errorf("%q 不应存在", name)
		}
	}
}

// TestRegistry_SnapshotAndNamesAreCopies Names 和 Snapshot 返回的是副本，改动不影响注册表。
func TestRegistry_SnapshotAndNamesAreCopies(t *testing.T) {
	r := NewRegistry()
	r.Names()[0] = "changed"
	if r.Names()[0] == "changed" {
		t.Fatal("Names 应返回副本")
	}
	c := counterOf(t, r, MediaSource)
	release := c.Track()
	snap := r.Snapshot()
	snap[MediaSource] = 99
	if got := r.Snapshot()[MediaSource]; got != 1 {
		t.Fatalf("got %d", got)
	}
	release()
	if len(r.Snapshot()) != 16 {
		t.Fatal("快照应包含全部 16 个键")
	}
}

// TestRegistry_Independent 两个注册表的计数互不影响（没有全局状态）。
func TestRegistry_Independent(t *testing.T) {
	a, b := NewRegistry(), NewRegistry()
	ca := counterOf(t, a, TcpSession)
	ca.Track()
	if got := b.Snapshot()[TcpSession]; got != 0 {
		t.Fatalf("got %d", got)
	}
}

// TestCounter_TrackAndRelease 创建时 +1，释放时 -1。
func TestCounter_TrackAndRelease(t *testing.T) {
	c, ok := NewRegistry().Counter(Socket)
	if !ok {
		t.Fatal("Socket 应存在")
	}
	r1, r2 := c.Track(), c.Track()
	if c.Count() != 2 {
		t.Fatalf("got %d", c.Count())
	}
	r1()
	if c.Count() != 1 {
		t.Fatalf("got %d", c.Count())
	}
	r2()
	if c.Count() != 0 {
		t.Fatalf("got %d", c.Count())
	}
}

// TestCounter_ReleaseTwiceOnce 同一个 release 调用多次只减一次。
func TestCounter_ReleaseTwiceOnce(t *testing.T) {
	c := counterOf(t, NewRegistry(), TcpServer)
	keep := c.Track()
	r := c.Track()
	r()
	r()
	r()
	if c.Count() != 1 {
		t.Fatalf("got %d", c.Count())
	}
	keep()
}

// TestCounter_NeverNegative 数值读出来不会是负数。
func TestCounter_NeverNegative(t *testing.T) {
	var c Counter
	c.n.Add(-3)
	if c.Count() != 0 {
		t.Fatalf("got %d", c.Count())
	}
}

// TestCounter_Concurrent 并发创建和释放，配合 -race；最终回到 0。
func TestCounter_Concurrent(t *testing.T) {
	c := counterOf(t, NewRegistry(), UdpSession)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 500 {
				r := c.Track()
				r()
				r()
			}
		}()
	}
	wg.Wait()
	if c.Count() != 0 {
		t.Fatalf("got %d", c.Count())
	}
}
