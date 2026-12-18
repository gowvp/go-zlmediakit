package httpcookie

import (
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock 是可以手动拨动的时钟。
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

// now 返回当前假时间。
func (f *fakeClock) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}

// advance 把假时间往后拨 d。
func (f *fakeClock) advance(d time.Duration) {
	f.mu.Lock()
	f.t = f.t.Add(d)
	f.mu.Unlock()
}

// newTestManager 返回用假时钟的管理器。
func newTestManager() (*Manager, *fakeClock) {
	clk := &fakeClock{t: time.Date(2026, 12, 18, 4, 58, 16, 0, time.UTC)}
	return New(clk.now), clk
}

// newFixedManager 返回用假时钟的管理器，不需要推进时间的用例用它。
func newFixedManager() *Manager {
	m, clk := newTestManager()
	_ = clk.t // 时钟固定不动
	return m
}

// TestHeaderFormat Set-Cookie 的文字格式：分号后无空格，时间是月份在日前面的格式，值是 32 位小写十六进制。
func TestHeaderFormat(t *testing.T) {
	m := newFixedManager()
	c := m.Add("ZLM_UNLOGIN", time.Minute)
	if !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(c.Value()) {
		t.Fatalf("值不是 32 位十六进制: %q", c.Value())
	}
	want := "ZLM_UNLOGIN=" + c.Value() + ";expires=Fri, Dec 18 2026 04:59:16 GMT;path=/"
	if got := c.Header("/"); got != want {
		t.Fatalf("Header = %q，期望 %q", got, want)
	}
	if c.Name() != "ZLM_UNLOGIN" {
		t.Fatalf("Name = %q", c.Name())
	}
}

// TestGetAndExpire 过期后查不到；刚好到期那一刻仍然有效（严格大于才算过期）。
func TestGetAndExpire(t *testing.T) {
	m, clk := newTestManager()
	c := m.Add("a", 60*time.Second)
	if m.Get("a", c.Value()) != c {
		t.Fatal("刚登记应该查得到")
	}
	clk.advance(60 * time.Second)
	if m.Get("a", c.Value()) == nil {
		t.Fatal("刚好到期那一刻仍应有效")
	}
	clk.advance(time.Millisecond)
	if m.Get("a", c.Value()) != nil {
		t.Fatal("过期后应该查不到")
	}
	if m.Get("a", "nope") != nil || m.Get("b", c.Value()) != nil {
		t.Fatal("值或名字不对应该查不到")
	}
}

// TestFromHeader 覆盖官方版的查找规则：子串匹配、取到分号为止、空值改取到末尾、名字不在返回 nil。
func TestFromHeader(t *testing.T) {
	m := newFixedManager()
	c := m.Add("ZLM_LOGINED", time.Hour)
	cases := []struct {
		name, header string
		want         bool
	}{
		{"only", "ZLM_LOGINED=" + c.Value(), true},
		{"semicolon", "a=1; ZLM_LOGINED=" + c.Value() + "; b=2", true},
		{"substring", "xZLM_LOGINED=" + c.Value(), true},
		{"empty header", "", false},
		{"other name", "ZLM_UNLOGIN=" + c.Value(), false},
		{"empty value", "ZLM_LOGINED=;", false},
		{"wrong value", "ZLM_LOGINED=abc", false},
		{"no equal", "ZLM_LOGINED", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := m.FromHeader("ZLM_LOGINED", tc.header) != nil; got != tc.want {
				t.Fatalf("FromHeader(%q) 命中=%v，期望 %v", tc.header, got, tc.want)
			}
		})
	}
}

// TestDeleteAndExpire 删除、提前过期、重复删除与 nil 都安全。
func TestDeleteAndExpire(t *testing.T) {
	m := newFixedManager()
	c := m.Add("a", time.Hour)
	m.Expire(c)
	if !strings.Contains(c.Header("/"), "expires=Fri, Dec 18 2026 04:58:16 GMT") {
		t.Fatalf("Expire 后过期时间应该是当前时刻: %q", c.Header("/"))
	}
	if m.Get("a", c.Value()) != nil || m.Len() != 0 {
		t.Fatal("Expire 后应已删除")
	}
	m.Expire(nil)
	m.Delete(c)
	m.Delete(nil)
}

// TestSweepOnAdd 登记新 Cookie 时顺带清理过期项，并且两次清理之间至少隔 sweepInterval。
func TestSweepOnAdd(t *testing.T) {
	m, clk := newTestManager()
	m.Add("a", time.Second)
	m.Add("b", time.Hour)
	clk.advance(2 * time.Second)
	m.Add("c", time.Hour)
	if m.Len() != 3 {
		t.Fatalf("间隔不足不清理，Len = %d，期望 3", m.Len())
	}
	clk.advance(sweepInterval)
	m.Add("d", time.Hour)
	if m.Len() != 3 {
		t.Fatalf("清理后应剩 b、c、d，Len = %d", m.Len())
	}
}

// TestDefaultClockAndConcurrency 默认时钟可用；并发登记、查询、删除在 -race 下没有数据竞争。
func TestDefaultClockAndConcurrency(t *testing.T) {
	m := New(nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				c := m.Add("n", time.Minute)
				if m.Get("n", c.Value()) == nil {
					t.Error("并发下登记后应查得到")
				}
				m.Delete(c)
			}
		})
	}
	wg.Wait()
}

// TestUIDMaxClient 同一用户标识下只留一个 Cookie：再登记时最老的被删掉；用户标识为空时每个 Cookie 各自独立。
func TestUIDMaxClient(t *testing.T) {
	m := newFixedManager()
	first := m.AddFor("N", "u1", time.Minute, nil)
	if first.UID() != "u1" || m.GetByUID("N", "u1") != first {
		t.Fatal("按用户标识找不到刚登记的 Cookie")
	}
	second := m.AddFor("N", "u1", time.Minute, nil)
	if m.Get("N", first.Value()) != nil || m.GetByUID("N", "u1") != second || m.Len() != 1 {
		t.Errorf("同一用户标识的旧 Cookie 应被顶掉，Len=%d", m.Len())
	}
	a, b := m.Add("N", time.Minute), m.Add("N", time.Minute)
	if a.UID() != a.Value() || m.Get("N", a.Value()) != a || m.Get("N", b.Value()) != b {
		t.Error("匿名 Cookie 的用户标识是它自己的值，互不影响")
	}
	if m.GetByUID("N", "") != nil || m.GetByUID("", "u1") != nil || m.GetByUID("N", "none") != nil || m.GetByUID("Other", "u1") != nil {
		t.Error("空用户标识、空名字、不存在的用户标识都应找不到")
	}
}

// TestAttachAndTouch 附加数据原样带回；Touch 让有效期从现在重新计；Header 的过期时间是当前时间加有效期。
func TestAttachAndTouch(t *testing.T) {
	m, clk := newTestManager()
	c := m.AddFor("N", "", 10*time.Second, "data")
	if c.Attach() != "data" {
		t.Error("附加数据丢了")
	}
	clk.advance(8 * time.Second)
	c.Touch()
	clk.advance(8 * time.Second)
	if m.Get("N", c.Value()) == nil {
		t.Error("Touch 之后 8 秒内不应过期")
	}
	if !strings.Contains(c.Header("/p"), "expires=Fri, Dec 18 2026 04:58:42 GMT;path=/p") {
		t.Errorf("过期时间应是当前时间加有效期: %s", c.Header("/p"))
	}
	clk.advance(11 * time.Second)
	if m.Get("N", c.Value()) != nil {
		t.Error("超过有效期应过期")
	}
}

// TestUIDIndexCleanup 过期清理和删除都要同步清掉用户标识索引，不留悬空项。
func TestUIDIndexCleanup(t *testing.T) {
	m, clk := newTestManager()
	c := m.AddFor("N", "u", time.Second, nil)
	m.Delete(c)
	if m.GetByUID("N", "u") != nil {
		t.Error("删除后按用户标识不应再找到")
	}
	m.AddFor("N", "u", time.Second, nil)
	clk.advance(time.Minute)
	m.Add("Other", time.Minute) // 登记新 Cookie 时顺带清理过期项
	if m.GetByUID("N", "u") != nil || m.Len() != 1 {
		t.Errorf("过期项应被清理，Len=%d", m.Len())
	}
}
