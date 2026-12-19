package rtpsender

import (
	"context"
	"testing"
)

// TestPortPoolGetPut 端口池取出后可以归还再次取出。
func TestPortPoolGetPut(t *testing.T) {
	p := newPortPool("30000-30010")
	pos, err := p.get()
	if err != nil {
		t.Fatal(err)
	}
	p.put(pos)
	if len(p.free) == 0 {
		t.Fatal("归还后应有空闲口")
	}
}

// TestAllocSockPair 能绑定一对 UDP 端口并正确释放。
func TestAllocSockPair(t *testing.T) {
	p := newPortPool("30000-35000")
	sp, err := allocSockPair(context.Background(), p, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if sp.localRTPPort() == 0 {
		t.Fatal("应有 RTP 端口")
	}
	sp.release()
}

// TestNewPortPoolBadRange 非法范围回退默认值且仍能分配。
func TestNewPortPoolBadRange(t *testing.T) {
	p := newPortPool("not-a-range")
	if _, err := p.get(); err != nil {
		t.Fatal(err)
	}
}
