package media

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testWait 是 FindWait 测试里「应该很快得到结果」的最长等待，超过就判失败（不是固定睡眠）。
const testWait = 5 * time.Second

// newTestRegistry 创建注册表，maxWait 是先播后推的最长等待。
func newTestRegistry(enableVhost bool, maxWait time.Duration) *Registry {
	return NewRegistry(func() RegistryConfig { return RegistryConfig{EnableVhost: enableVhost, MaxStreamWait: maxWait} })
}

// newTestSource 创建一路 live/test 的流。
func newTestSource(schema, stream string) *Source {
	return NewSource(schema, MediaTuple{Vhost: DefaultVhost, App: "live", Stream: stream}, false, nil)
}

// TestRegistryRegisterFind 注册后能按四层键精确找到，不同协议互不影响，同名流各协议各一条。
func TestRegistryRegisterFind(t *testing.T) {
	r := newTestRegistry(false, 0)
	rtmp, rtsp := newTestSource(SchemaRTMP, "a"), newTestSource(SchemaRTSP, "a")
	for _, s := range []*Source{rtmp, rtsp} {
		if err := r.Register(s); err != nil {
			t.Fatal(err)
		}
	}
	if r.Find(SchemaRTMP, DefaultVhost, "live", "a") != rtmp || r.Find(SchemaRTSP, DefaultVhost, "live", "a") != rtsp {
		t.Fatal("按协议查找结果不对")
	}
	if r.Find(SchemaHLS, DefaultVhost, "live", "a") != nil {
		t.Error("没注册的协议不应找到")
	}
	if got := r.List("", "", "live", "a"); len(got) != 2 {
		t.Errorf("同一路流应有 2 条记录，实际 %d", len(got))
	}
}

// TestRegistryFindEmptyArgs app 或 stream 为空是遍历而不是查找，返回 nil；vhost 为空用默认虚拟主机；关闭虚拟主机时任何 vhost 都落到默认。
func TestRegistryFindEmptyArgs(t *testing.T) {
	r := newTestRegistry(false, 0)
	s := newTestSource(SchemaRTMP, "a")
	if err := r.Register(s); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{"", "a"}, {"live", ""}, {"", ""}} {
		if r.Find(SchemaRTMP, "", c[0], c[1]) != nil {
			t.Errorf("app=%q stream=%q 不应找到", c[0], c[1])
		}
	}
	if r.Find(SchemaRTMP, "", "live", "a") != s || r.Find(SchemaRTMP, "other.com", "live", "a") != s {
		t.Error("关闭虚拟主机时应忽略 vhost")
	}
	on := newTestRegistry(true, 0)
	v := NewSource(SchemaRTMP, MediaTuple{Vhost: "v1", App: "live", Stream: "a"}, true, nil)
	if err := on.Register(v); err != nil {
		t.Fatal(err)
	}
	if on.Find(SchemaRTMP, "v1", "live", "a") != v || on.Find(SchemaRTMP, "v2", "live", "a") != nil {
		t.Error("开启虚拟主机时按 vhost 隔离")
	}
	if on.Find(SchemaRTMP, "", "live", "a") != nil {
		t.Error("vhost 为空查默认虚拟主机，不应命中 v1")
	}
}

// TestRegistryDuplicate 同一个对象重复注册是幂等的（不重复发事件）；同名另一个对象被拒绝；
// 注销后同名可以重新注册；重复注销、注销别人的对象都返回 false 且不发事件。
func TestRegistryDuplicate(t *testing.T) {
	r := newTestRegistry(false, 0)
	var regs, unregs int
	r.Changed.Subscribe(func(e ChangedEvent) {
		if e.Regist {
			regs++
		} else {
			unregs++
		}
	})
	a, b := newTestSource(SchemaRTMP, "a"), newTestSource(SchemaRTMP, "a")
	if err := r.Register(a); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(a); err != nil {
		t.Errorf("同一对象重复注册应成功: %v", err)
	}
	if err := r.Register(b); !errors.Is(err, ErrSourceExists) {
		t.Errorf("同名对象应返回 ErrSourceExists，实际 %v", err)
	}
	if r.Unregister(b) {
		t.Error("不能注销别人的对象")
	}
	if !r.Unregister(a) || r.Unregister(a) || a.Unregister() {
		t.Error("注销应只成功一次")
	}
	if err := r.Register(b); err != nil {
		t.Errorf("注销后应能重新注册: %v", err)
	}
	if regs != 2 || unregs != 1 {
		t.Errorf("事件数 注册=%d 注销=%d，期望 2 和 1", regs, unregs)
	}
	if !b.Unregister() || r.Find(SchemaRTMP, DefaultVhost, "live", "a") != nil {
		t.Error("Source.Unregister 应注销并让查找失败")
	}
}

// TestRegistryFindAnyOrder 不指定协议时按 rtmp、rtsp、ts、fmp4、hls、hls.fmp4 的顺序返回第一个。
func TestRegistryFindAnyOrder(t *testing.T) {
	r := newTestRegistry(false, 0)
	order := []string{SchemaHLSFMP4, SchemaHLS, SchemaFMP4, SchemaTS, SchemaRTSP, SchemaRTMP}
	for _, sc := range order {
		if err := r.Register(newTestSource(sc, "a")); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{SchemaRTMP, SchemaRTSP, SchemaTS, SchemaFMP4, SchemaHLS, SchemaHLSFMP4} {
		got := r.FindAny("", "live", "a")
		if got == nil || got.Schema() != want {
			t.Fatalf("期望 %s，实际 %v", want, got)
		}
		r.Unregister(got)
	}
	if r.FindAny("", "live", "a") != nil {
		t.Error("全部注销后不应找到")
	}
}

// TestRegistryListFilter 空字段是通配，结果按协议、vhost、app、stream 排序；ForEach 里可以安全注销。
func TestRegistryListFilter(t *testing.T) {
	r := newTestRegistry(true, 0)
	mk := func(schema, vhost, app, stream string) {
		if err := r.Register(NewSource(schema, MediaTuple{Vhost: vhost, App: app, Stream: stream}, true, nil)); err != nil {
			t.Fatal(err)
		}
	}
	mk(SchemaRTSP, "v1", "live", "b")
	mk(SchemaRTMP, "v1", "live", "b")
	mk(SchemaRTMP, "v2", "live", "a")
	mk(SchemaRTMP, "v1", "rec", "a")
	if n := len(r.List("", "", "", "")); n != 4 {
		t.Errorf("全部 = %d", n)
	}
	got := r.List(SchemaRTMP, "", "", "")
	if len(got) != 3 || got[0].tuple.ShortURL() != "v1/live/b" || got[2].tuple.ShortURL() != "v2/live/a" {
		t.Errorf("rtmp 列表顺序不对: %v", got)
	}
	if n := len(r.List("", "v1", "live", "")); n != 2 {
		t.Errorf("v1/live = %d", n)
	}
	r.ForEach(func(s *Source) { s.Unregister() }, "", "", "", "")
	if n := len(r.List("", "", "", "")); n != 0 {
		t.Errorf("遍历注销后剩 %d", n)
	}
	if len(r.m) != 0 {
		t.Errorf("注册表里留有空壳: %v", r.m)
	}
}

// TestRegistryFindWaitImmediate 流已经存在时 FindWait 立刻返回，不发「未找到」事件。
func TestRegistryFindWaitImmediate(t *testing.T) {
	r := newTestRegistry(false, testWait)
	s := newTestSource(SchemaRTMP, "a")
	if err := r.Register(s); err != nil {
		t.Fatal(err)
	}
	r.NotFound.Subscribe(func(NotFoundEvent) { t.Error("流存在时不应发未找到事件") })
	info, err := ParseMediaInfo("rtmp://127.0.0.1/live/a", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.FindWait(context.Background(), info, nil); got != s {
		t.Fatalf("got %v", got)
	}
}

// TestRegistryFindWaitRegisterLater 先播后推（允许超长：要协调多个等待者、事件和注册三方，拆开会丢掉时序关系）：发布未找到事件后，流在等待期内注册，所有等待者都被唤醒。
func TestRegistryFindWaitRegisterLater(t *testing.T) {
	r := newTestRegistry(false, testWait)
	var notFound atomic.Int32
	waiting := make(chan struct{}, 8)
	r.NotFound.Subscribe(func(e NotFoundEvent) {
		if e.Info.Stream != "later" || e.Sock == nil || e.Sock.PeerIP != "1.2.3.4" {
			t.Errorf("未找到事件内容不对: %+v", e)
		}
		notFound.Add(1)
		waiting <- struct{}{}
	})
	info, err := ParseMediaInfo("rtmp://127.0.0.1/live/later", false)
	if err != nil {
		t.Fatal(err)
	}
	const waiters = 4
	results := make(chan *Source, waiters)
	for range waiters {
		go func() { results <- r.FindWait(context.Background(), info, &SockInfo{PeerIP: "1.2.3.4"}) }()
	}
	for range waiters {
		select {
		case <-waiting:
		case <-time.After(testWait):
			t.Fatal("没收到未找到事件")
		}
	}
	s := newTestSource(SchemaRTMP, "later")
	if err := r.Register(s); err != nil {
		t.Fatal(err)
	}
	for range waiters {
		select {
		case got := <-results:
			if got != s {
				t.Fatalf("等待者得到 %v", got)
			}
		case <-time.After(testWait):
			t.Fatal("等待者没被唤醒")
		}
	}
	if notFound.Load() != waiters {
		t.Errorf("未找到事件数 = %d", notFound.Load())
	}
}

// TestRegistryFindWaitEnds（允许超长：五个子用例共用一份描述，表驱动拆开反而更难读）超时、context 取消、订阅者 Reject 三种情况都返回 nil；注册了别的流不会唤醒。
func TestRegistryFindWaitEnds(t *testing.T) {
	info := MediaInfo{Schema: SchemaRTMP, MediaTuple: MediaTuple{Vhost: DefaultVhost, App: "live", Stream: "x"}}
	t.Run("超时", func(t *testing.T) {
		r := newTestRegistry(false, 50*time.Millisecond)
		if got := r.FindWait(context.Background(), info, nil); got != nil {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("等待时间为0", func(t *testing.T) {
		r := newTestRegistry(false, 0)
		if got := r.FindWait(context.Background(), info, nil); got != nil {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("context取消", func(t *testing.T) {
		r := newTestRegistry(false, testWait)
		ctx, cancel := context.WithCancel(context.Background())
		r.NotFound.Subscribe(func(NotFoundEvent) { cancel() })
		if got := r.FindWait(ctx, info, nil); got != nil {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("Reject", func(t *testing.T) {
		r := newTestRegistry(false, testWait)
		r.NotFound.Subscribe(func(e NotFoundEvent) { e.Reject() })
		if got := r.FindWait(context.Background(), info, nil); got != nil {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("别的流注册不唤醒", func(t *testing.T) {
		r := newTestRegistry(false, 100*time.Millisecond)
		r.NotFound.Subscribe(func(NotFoundEvent) {
			if err := r.Register(newTestSource(SchemaRTMP, "other")); err != nil {
				t.Error(err)
			}
		})
		if got := r.FindWait(context.Background(), info, nil); got != nil {
			t.Fatalf("got %v", got)
		}
	})
}

// TestRegistryConcurrent 多个 goroutine 同时注册同名流（只有一个成功）、注册与注销交错、同时遍历（配合 -race）。
func TestRegistryConcurrent(t *testing.T) {
	r := newTestRegistry(false, 0)
	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if r.Register(newTestSource(SchemaRTMP, "same")) == nil {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatalf("同名注册成功 %d 次，应为 1", ok.Load())
	}
	for i := range 8 {
		wg.Go(func() {
			s := newTestSource(SchemaRTSP, string(rune('a'+i)))
			for range 50 {
				if err := r.Register(s); err != nil {
					t.Error(err)
				}
				r.List("", "", "", "")
				r.Find(SchemaRTSP, "", "live", s.tuple.Stream)
				s.Unregister()
			}
		})
	}
	wg.Wait()
	if n := len(r.List("", "", "", "")); n != 1 {
		t.Errorf("剩余 %d 条，应只剩 same", n)
	}
}

// TestRegistryConfigReload 配置每次现读：关闭虚拟主机的开关变化后，查找立刻按新值处理。
func TestRegistryConfigReload(t *testing.T) {
	var enable atomic.Bool
	r := NewRegistry(func() RegistryConfig { return RegistryConfig{EnableVhost: enable.Load()} })
	s := newTestSource(SchemaRTMP, "a")
	if err := r.Register(s); err != nil {
		t.Fatal(err)
	}
	if r.Find(SchemaRTMP, "v9", "live", "a") != s {
		t.Fatal("关闭虚拟主机时应落到默认")
	}
	enable.Store(true)
	if r.Find(SchemaRTMP, "v9", "live", "a") != nil {
		t.Error("开启后 v9 不应命中默认虚拟主机的流")
	}
}
