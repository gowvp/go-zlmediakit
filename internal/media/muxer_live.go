package media

import "log/slog"

// container 查找当前复用器实际登记的直播容器，兼容推流时自动登记的输出，不能操作同名的其他推流。
func (m *Muxer) container(reg *Registry, k OutputKind) *Source {
	if reg == nil {
		return nil
	}
	t := m.tuple
	src := reg.Find(string(k), t.Vhost, t.App, t.Stream)
	if src != nil && src.muxer() == m {
		return src
	}
	return nil
}

// setupContainer 沿用自动输出的登记方式，播放端按订阅独立封装，不向共用帧环重复写帧。
func (m *Muxer) setupContainer(reg *Registry, k OutputKind, start bool) bool {
	if reg == nil {
		return false
	}
	m.recordMu.Lock()
	defer m.recordMu.Unlock()
	current := m.container(reg, k)
	if !start {
		if current != nil {
			current.Unregister()
			m.mu.Lock()
			delete(m.live, k)
			m.mu.Unlock()
		}
		return true
	}
	m.mu.RLock()
	closed, origin := m.closed, m.origin
	m.mu.RUnlock()
	if closed || origin == nil {
		return false
	}
	if current != nil {
		return true
	}
	src := NewSource(string(k), m.tuple, reg.cfg().EnableVhost, m.cfg.Clock)
	src.dynamic = true
	src.SetOrigin(origin)
	src.SetAttachment(m)
	if err := reg.Register(src); err != nil {
		slog.Warn("登记直播输出失败", "url", src.URL(), "err", err)
		return false
	}
	return m.keepContainer(k, src)
}

// keepContainer 把新输出加入关流清单，注册回调期间推流已结束时立即撤回本次登记。
func (m *Muxer) keepContainer(k OutputKind, src *Source) bool {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		src.Unregister()
		return false
	}
	if m.live == nil {
		m.live = make(map[OutputKind]*Source)
	}
	m.live[k] = src
	m.mu.Unlock()
	return true
}
