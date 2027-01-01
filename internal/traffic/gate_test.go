package traffic

import (
	"sync"
	"testing"
)

// TestGateLifecycle 验证默认关闭、已结束会话保留、关闭释放以及重启周期不串账。
func TestGateLifecycle(t *testing.T) {
	var gate Gate
	key := Key{"v", "app", "stream"}
	if c := gate.Open(key); c != nil || gate.current.Load() != nil || gate.Snapshot().Enabled {
		t.Fatal("default gate allocates tracker")
	}
	gate.Enable()
	old := gate.Open(key)
	old.In(100)
	old.Out(200)
	s := gate.Snapshot()
	if !s.Enabled || s.Epoch == "" || len(s.Data) != 1 {
		t.Fatal(s)
	}
	gate.Disable()
	old.Out(100)
	old.Close()
	if old.outbound.Load() != 200 || gate.current.Load() != nil || len(old.owner.streams) != 0 {
		t.Fatal("disabled epoch retained or counted")
	}
	gate.Enable()
	c := gate.Open(key)
	c.Out(300)
	c.Close()
	s2 := gate.Snapshot()
	if s.Epoch == s2.Epoch || len(s2.Data) != 1 || s2.Data[0].OutboundBytes != 300 {
		t.Fatal(s2)
	}
}

// TestGateConcurrentDisable 在媒体线程写计数、读取快照和关闭同时发生时验证安全释放。
func TestGateConcurrentDisable(t *testing.T) {
	var gate Gate
	gate.Enable()
	c := gate.Open(Key{"v", "app", "stream"})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 1000 {
				c.Out(1)
				if snap := gate.Snapshot(); snap.Enabled && snap.Epoch == "" {
					t.Error("enabled but empty epoch")
				}
			}
		})
	}
	gate.Disable()
	wg.Wait()
	c.Close()
	if gate.Snapshot().Enabled || gate.Open(Key{"v", "a", "s"}) != nil {
		t.Fatal("shutdown failed")
	}
}

// TestFinalAcknowledgement 只有最终回调确认且仍无连接，才清掉对应代的累计；重连后产生新代。
func TestFinalAcknowledgement(t *testing.T) {
	var gate Gate
	gate.Enable()
	key := Key{"v", "a", "s"}
	c := gate.Open(key)
	c.In(10)
	c.Out(20)
	c.Close()
	first := gate.Snapshot()
	if !first.FreshEpoch || len(first.Data) != 1 {
		t.Fatal(first)
	}
	reopened := gate.Open(key)
	if removed := gate.Acknowledge(first); len(removed) != 0 {
		t.Fatal("deleted active generation", removed)
	}
	reopened.Close() // 即使零额外字节，连接生命周期也已变化。
	if removed := gate.Acknowledge(first); len(removed) != 0 {
		t.Fatal("deleted reopened generation", removed)
	}
	latest := gate.Snapshot()
	if latest.FreshEpoch || len(latest.Data) != 1 || latest.Data[0].Generation != first.Data[0].Generation {
		t.Fatal(latest)
	}
	if removed := gate.Acknowledge(latest); len(removed) != 1 || removed[0] != key {
		t.Fatal("final idle entry not removed", removed)
	}
	if now := gate.Snapshot(); len(now.Data) != 0 || now.Evictions != 0 {
		t.Fatal(now)
	}
	next := gate.Open(key)
	next.Out(7)
	next.Close()
	now := gate.Snapshot()
	if now.Data[0].Generation == latest.Data[0].Generation || now.Data[0].OutboundBytes != 7 {
		t.Fatal(now)
	}
	if removed := gate.Acknowledge(latest); len(removed) != 0 {
		t.Fatal("stale acknowledgement removed new generation", removed)
	}
}
