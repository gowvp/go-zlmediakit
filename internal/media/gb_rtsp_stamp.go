package media

// gbRTSPZeroStamp 仅修正GB PS 派生 RTSP的首个真实零值被旧修正器折叠的增量。
// 一旦判断完毕只保留固定原始增量，后续跳变与回退仍由原修正器处理。
type gbRTSPZeroStamp struct {
	seen, decided        bool
	firstRevised, offset uint64
}

// observe 比较真实输入和经过旧修正的时间戳；只有确切碰撞且合法原增量才修复。
func (s *gbRTSPZeroStamp) observe(raw, revised uint64) uint64 {
	if s.decided {
		return s.offset
	}
	if !s.seen {
		s.seen = true
		s.firstRevised = revised
		s.decided = raw != 0
		return 0
	}
	if raw == 0 {
		return 0
	}
	s.decided = true
	if raw <= uint64(defaultMaxDelta) && revised == s.firstRevised {
		s.offset = raw
	}
	return s.offset
}

// gbRTSPStampOffset 在每条源轨道独立记录真实零起点；资格丢失后不新增修正，已生效的时轴不回退。
func (m *Muxer) gbRTSPStampOffset(index int, raw, revised uint64) uint64 {
	o := m.Origin()
	ps, ok := o.(interface{ SupportsPSRTSPZeroStamp() bool })
	supported := ok && ps.SupportsPSRTSPZeroStamp()
	m.stampMu.Lock()
	defer m.stampMu.Unlock()
	s, exists := m.gbRTSPStamps[index]
	if !exists && !supported {
		return 0
	}
	if !supported && !s.decided {
		s.decided = true
	}
	off := s.observe(raw, revised)
	if m.gbRTSPStamps == nil {
		m.gbRTSPStamps = make(map[int]gbRTSPZeroStamp)
	}
	m.gbRTSPStamps[index] = s
	return off
}
