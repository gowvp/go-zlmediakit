package traffic

import "sync/atomic"

// Gate 是轻量开关。关闭时没有 Tracker、流表或连接计数，媒体只在会话建立时读开关。
type Gate struct {
	current atomic.Pointer[Tracker]
}

// Enable 开始新统计周期。调用者串行管理生命周期，同一周期不重复分配。
func (g *Gate) Enable() {
	if g.current.Load() == nil {
		g.current.Store(New())
	}
}

// Disable 停止统计，并解除旧表对所有连接和流的引用；旧会话持有的计数不再变化。
func (g *Gate) Disable() {
	if old := g.current.Swap(nil); old != nil {
		old.stop()
	}
}

// Open 只在本次会话建立时绑定计数器，关闭状态不分配资源。
func (g *Gate) Open(key Key) *Counter {
	if g == nil {
		return nil
	}
	return g.current.Load().Open(key)
}

// Snapshot 关闭时返回明确的空快照，不访问旧周期的统计。
func (g *Gate) Snapshot() Snapshot {
	if g == nil {
		return Snapshot{}
	}
	t := g.current.Load()
	if t == nil {
		return Snapshot{}
	}
	return t.Snapshot()
}

// Acknowledge 只确认当前统计周期已成功发送的快照；查询不会调用此方法。
func (g *Gate) Acknowledge(snap Snapshot) []Key {
	if g == nil {
		return nil
	}
	if t := g.current.Load(); t != nil {
		return t.acknowledge(snap)
	}
	return nil
}
