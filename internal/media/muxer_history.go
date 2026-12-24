package media

import "github.com/gowvp/go-zlmediakit/internal/ring"

// WithFrameHistory 在输入分发与写帧环的同一锁内执行准备操作。
// 只有需要冷启动重放时才调用 snapshot 复制已有帧引用，不复制媒体载荷；禁止在回调中进行网络写入。
func (m *Muxer) WithFrameHistory(fn func(snapshot func() []ring.Item[FrameRef])) {
	m.frameMu.Lock()
	defer m.frameMu.Unlock()
	fn(func() []ring.Item[FrameRef] {
		m.mu.RLock()
		closed := m.closed
		m.mu.RUnlock()
		if closed || m.historyInvalid {
			return nil
		}
		if r := m.ring.Load(); r != nil {
			return r.Cached()
		}
		return nil
	})
}

// InvalidateFrameHistory 标记丢包后历史不再适合冷启动，不干预既有录像及其他帧订阅。
func (m *Muxer) InvalidateFrameHistory() {
	m.frameMu.Lock()
	m.historyInvalid = true
	m.frameMu.Unlock()
}
