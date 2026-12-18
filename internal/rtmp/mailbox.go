package rtmp

import "sync"

// mailbox 是会话主循环的信箱：别的 goroutine（鉴权、查找流）把要在主循环里执行的函数投进来。
// 信箱关闭后再投递会失败，已经投进去但还没执行的函数在会话收尾时统一以 alive=false 执行，
// 这样“拿到了资源却没人接手”的情况不会泄漏。
type mailbox struct {
	mu     sync.Mutex
	queue  []func(alive bool)
	closed bool
	signal chan struct{}
}

// newMailbox 创建信箱。
func newMailbox() *mailbox {
	return &mailbox{signal: make(chan struct{}, 1)}
}

// put 投递一个函数，信箱已关闭时返回 false，调用方要自己释放手里的资源。
func (m *mailbox) put(fn func(alive bool)) bool {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false
	}
	m.queue = append(m.queue, fn)
	m.mu.Unlock()
	select {
	case m.signal <- struct{}{}:
	default:
	}
	return true
}

// take 取走当前排队的全部函数。
func (m *mailbox) take() []func(alive bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.queue
	m.queue = nil
	return out
}

// close 关闭信箱并返回还没执行的函数。
func (m *mailbox) close() []func(alive bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	out := m.queue
	m.queue = nil
	return out
}
