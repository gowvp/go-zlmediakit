package netx

import (
	"net"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
)

// idPattern 是会话 id 的格式："<自增序号>-<fd>"。
var idPattern = regexp.MustCompile(`^[1-9][0-9]*-(-1|[0-9]+)$`)

// TestRegistry_ListAndGet 登记的会话能按 id 查到、按创建顺序列出，id 格式是 "序号-fd"，序号递增。
func TestRegistry_ListAndGet(t *testing.T) {
	r := NewRegistry()
	id1, rm1 := r.Add(SessionInfo{Kind: "a", Proto: TCP, PeerPort: 1}, 7, func() {})
	id2, rm2 := r.Add(SessionInfo{Kind: "b", Proto: UDP, PeerPort: 2}, 8, func() {})
	defer rm1()
	defer rm2()
	if id1 != "1-7" || id2 != "2-8" {
		t.Fatalf("id = %q, %q", id1, id2)
	}
	list := r.List()
	if len(list) != 2 || list[0].ID != id1 || list[1].ID != id2 || r.Len() != 2 {
		t.Fatalf("List = %+v", list)
	}
	if got, ok := r.Get(id2); !ok || got.Kind != "b" || got.PeerPort != 2 || got.ID != id2 {
		t.Fatalf("Get = %+v %v", got, ok)
	}
}

// TestRegistry_KickUnknown 踢不存在的会话返回 false，不 panic。
func TestRegistry_KickUnknown(t *testing.T) {
	r := NewRegistry()
	for _, id := range []string{"", "nope", "999-1", "中文"} {
		if r.Kick(id) {
			t.Fatalf("Kick(%q) 应当返回 false", id)
		}
		if _, ok := r.Get(id); ok {
			t.Fatalf("Get(%q) 应当查不到", id)
		}
	}
}

// TestRegistry_KickTwice 同一个会话踢两次：第一次执行踢人动作并返回 true，第二次返回 false 且不再执行动作。
func TestRegistry_KickTwice(t *testing.T) {
	r := NewRegistry()
	var n atomic.Int32
	id, remove := r.Add(SessionInfo{}, 3, func() { n.Add(1) })
	defer remove()
	if !r.Kick(id) || r.Kick(id) {
		t.Fatal("第一次应为 true，第二次应为 false")
	}
	if n.Load() != 1 {
		t.Fatalf("踢人动作执行了 %d 次", n.Load())
	}
}

// TestRegistry_RemoveOnClose 注销函数可重复调用；注销后查不到，再踢返回 false，踢人动作不执行。
func TestRegistry_RemoveOnClose(t *testing.T) {
	r := NewRegistry()
	called := false
	id, remove := r.Add(SessionInfo{}, 3, func() { called = true })
	remove()
	remove()
	if _, ok := r.Get(id); ok || r.Len() != 0 || r.Kick(id) || called {
		t.Fatal("注销后会话应当消失")
	}
}

// TestRegistry_Concurrent 多个 goroutine 同时登记、列出、踢人，配合 -race 检查数据竞争，id 不重复。
func TestRegistry_Concurrent(t *testing.T) {
	r := NewRegistry()
	var mu sync.Mutex
	seen := map[string]bool{}
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, remove := r.Add(SessionInfo{PeerPort: i}, i, func() {})
			mu.Lock()
			if seen[id] {
				t.Errorf("id 重复：%s", id)
			}
			seen[id] = true
			mu.Unlock()
			r.List()
			if i%2 == 0 {
				r.Kick(id)
			} else {
				remove()
			}
		}()
	}
	wg.Wait()
	if r.Len() != 0 {
		t.Fatalf("还剩 %d 个会话", r.Len())
	}
}

// TestRawFD 系统套接字能取到 fd，不是系统套接字的取不到（-1）。
func TestRawFD(t *testing.T) {
	cli, srv := tcpPair(t)
	if fd := rawFD(cli); fd < 0 {
		t.Fatalf("fd = %d", fd)
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if fd := rawFD(a); fd != -1 {
		t.Fatalf("net.Pipe 的 fd = %d", fd)
	}
	_ = srv.Close() // 尽力清理：测试结束
	if fd := rawFD(srv); fd != -1 {
		t.Fatalf("关闭后的 fd = %d", fd)
	}
}

// TestIDFormat 服务里真实产生的 id 符合格式（用正则单独校验，防止拼接方式被改坏）。
func TestIDFormat(t *testing.T) {
	r := NewRegistry()
	id, remove := r.Add(SessionInfo{}, -1, func() {})
	defer remove()
	if !idPattern.MatchString(id) {
		t.Fatalf("id %q 格式不对", id)
	}
}
