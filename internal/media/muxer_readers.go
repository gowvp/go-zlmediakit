package media

import (
	"log/slog"
)

// 能被 SetupRecord 开关的输出类型，对应官方 Recorder::type。
var recordKinds = []OutputKind{OutputHLS, OutputHLSFMP4, OutputMP4, OutputFMP4, OutputTS}

// 编译期检查：Muxer 能作为流来源的「人数变化」观察者和总人数提供者。
var (
	_ ReaderObserver     = (*Muxer)(nil)
	_ TotalReaderCounter = (*Muxer)(nil)
)

// ownReaders 统计各输出和帧分发环自己的观看人数。MP4 录制默认不算观众，开了 mp4_as_player 才算一个。
func (m *Muxer) ownReaders() int {
	total := 0
	if m.cfg.DirectReaders != nil {
		total += m.cfg.DirectReaders()
	}
	for _, o := range m.snapshot(trackReadyOrder) {
		total += o.ReaderCount()
	}
	m.mu.RLock()
	if m.outputs[OutputMP4] != nil && m.opt.MP4AsPlayer {
		total++
	}
	m.mu.RUnlock()
	if r := m.ring.Load(); r != nil {
		total += r.Readers()
	}
	return total
}

// TotalReaders 返回总观看人数。来源侧监听者实现了 TotalReaderCounter 时由它接管，否则用自己的统计。
func (m *Muxer) TotalReaders() int {
	if c, ok := m.getDelegate().(TotalReaderCounter); ok {
		return c.TotalReaders()
	}
	return m.ownReaders()
}

// OnReaderChanged 在任何一路输出的观看人数变化时调用（src 可以为 nil，表示来自帧分发环）。
// 还有人看就取消待执行的「无人观看」处理；没人看就启动一个延迟任务，到点仍没人看时：
// MP4 点播直接关流；直播发无人观看事件，并在 auto_close 打开时关流。
func (m *Muxer) OnReaderChanged(_ *Source, size int) {
	total := m.TotalReaders()
	if m.cfg.BroadcastPlayerCount && m.ev.PlayerCountChanged != nil {
		m.ev.PlayerCountChanged(m.tuple, total)
	}
	m.timerMu.Lock()
	defer m.timerMu.Unlock()
	m.cancelTimerLocked()
	m.mu.RLock()
	closed := m.closed
	m.mu.RUnlock()
	if closed || size > 0 || total > 0 {
		return
	}
	m.stopTimer = m.cfg.AfterFunc(m.cfg.NoneReaderDelay, m.onNoneReaderTimeout)
}

// cancelTimerLocked 取消待执行的无人观看任务，调用者持有 timerMu。
func (m *Muxer) cancelTimerLocked() {
	if m.stopTimer != nil {
		m.stopTimer()
		m.stopTimer = nil
	}
}

// onNoneReaderTimeout 在无人观看的延迟到点时执行。
func (m *Muxer) onNoneReaderTimeout() {
	if m.TotalReaders() > 0 {
		return
	}
	if m.cfg.RecordApp != "" && m.tuple.App == m.cfg.RecordApp {
		slog.Warn("MP4点播无人观看，自动关闭", "stream", m.tuple.Stream)
		m.closeSource()
		return
	}
	if m.ev.NoneReader != nil {
		m.ev.NoneReader()
	}
	if m.Option().AutoClose {
		slog.Warn("无人观看，按 auto_close 关闭流", "stream", m.tuple.Stream)
		m.closeSource()
	}
}

// closeSource 关闭整条流，没有登记关闭事件时什么也不做。
func (m *Muxer) closeSource() {
	if m.ev.CloseSource != nil {
		m.ev.CloseSource()
	}
}

// IsEnabled 返回现在是否有输出需要数据，用来让推流端在没人看时少做转换。
// 有人看时隔 NoneReaderDelay 才重新检查一次（省 CPU）；没人看时每次都检查。
func (m *Muxer) IsEnabled() bool {
	m.enabledMu.Lock()
	defer m.enabledMu.Unlock()
	now := m.cfg.Clock()
	if !m.enabled || now.Sub(m.lastEnabled) > m.cfg.NoneReaderDelay {
		m.enabled = m.anyEnabled()
		if m.enabled {
			m.lastEnabled = now
		}
	}
	return m.enabled
}

// anyEnabled 检查各输出是否需要数据；MP4 录制存在就一直需要，帧分发环有订阅者也需要。
func (m *Muxer) anyEnabled() bool {
	for _, o := range m.snapshot([]OutputKind{OutputRTMP, OutputRTSP, OutputTS, OutputFMP4, OutputHLS, OutputHLSFMP4}) {
		if o.IsEnabled() {
			return true
		}
	}
	if r := m.ring.Load(); r != nil && r.Readers() > 0 {
		return true
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.outputs[OutputMP4] != nil
}

// HasOutputs 返回是否至少创建了一路输出（开关打开但没有工厂的不算）。
// 没有输出时「没人观看就不用处理数据」的判断没有意义。
func (m *Muxer) HasOutputs() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, o := range m.outputs {
		if o != nil {
			return true
		}
	}
	return false
}

// IsRecording 返回某种录制/输出是否存在。
func (m *Muxer) IsRecording(k OutputKind) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.outputs[k] != nil
}

// SetupRecord 开始或停止一种录制。start 为真且还没有时用当前轨道和 GOP 缓存创建；
// 为假且存在时关闭并移除。customPath 对 hls、hls_fmp4（保存路径）和 mp4（保存路径）生效，
// maxSecond 只对 mp4 生效。不认识的类型返回 false。开了 mp4_as_player 时 MP4 的开关会触发人数检查。
func (m *Muxer) SetupRecord(k OutputKind, start bool, customPath string, maxSecond uint64) bool {
	if !isRecordKind(k) {
		return false
	}
	if k == OutputHLSFMP4 || k == OutputFMP4 || k == OutputTS {
		m.recordMu.Lock()
		defer m.recordMu.Unlock()
	}
	if start {
		m.startOutput(k, customPath, maxSecond)
		if k != OutputHLS && k != OutputMP4 {
			return m.IsRecording(k)
		}
	} else {
		m.stopOutput(k)
	}
	if k == OutputMP4 && m.Option().MP4AsPlayer {
		m.OnReaderChanged(nil, m.TotalReaders())
	}
	return true
}

// isRecordKind 判断是否是 SetupRecord 支持的类型。
func isRecordKind(k OutputKind) bool {
	for _, r := range recordKinds {
		if r == k {
			return true
		}
	}
	return false
}

// startOutput 创建一路录制并重放现有轨道和 GOP。录像和 fMP4 切片必须无缝切换到实时帧。
func (m *Muxer) startOutput(k OutputKind, customPath string, maxSecond uint64) {
	m.mu.Lock()
	if m.closed || m.outputs[k] != nil {
		m.mu.Unlock()
		return
	}
	switch k {
	case OutputHLS, OutputHLSFMP4:
		m.opt.HLSSavePath = customPath
	case OutputMP4:
		m.opt.MP4SavePath, m.opt.MP4MaxSecond = customPath, maxSecond
	}
	opt := m.opt
	m.mu.Unlock()
	out := m.create(k, opt)
	if out == nil {
		return
	}
	// Sink 分发时也持有轨道锁，所以先取轨道，再锁住录像从缓存切到实时帧的窗口。
	tracks := m.sink.Tracks(true)
	if k == OutputMP4 || k == OutputHLSFMP4 {
		m.frameMu.Lock()
		defer m.frameMu.Unlock()
		if m.IsRecording(k) {
			out.Close()
			return
		}
	}
	m.feedExisting(out, tracks)
	m.mu.Lock()
	if m.closed || m.outputs[k] != nil {
		m.mu.Unlock()
		out.Close()
		return
	}
	m.outputs[k] = out
	m.mu.Unlock()
}

// feedExisting 给新建的输出补上已就绪的轨道、完成通知和缓存的 GOP 帧。
func (m *Muxer) feedExisting(out Output, tracks []Track) {
	for _, t := range tracks {
		out.AddTrack(t)
	}
	out.AddTrackCompleted()
	if r := m.ring.Load(); r != nil {
		for _, it := range r.Cached() {
			out.InputFrame(it.Data.Value())
		}
	}
}

// stopOutput 移除并关闭一路输出，不存在时什么也不做。
func (m *Muxer) stopOutput(k OutputKind) {
	m.mu.Lock()
	out := m.outputs[k]
	delete(m.outputs, k)
	m.mu.Unlock()
	if out != nil {
		out.Close()
	}
}

// closeHLSOutputs 先关闭并摘掉 hls 输出。官方 MultiMediaSourceMuxer 析构时 hls 输出先收尾
// （最后一个切片写出索引、此时才注册 hls 流），其余协议的流随后才注销，
// 所以 hls 的注册通知排在所有注销通知之前。
func closeHLSOutputs(outs map[OutputKind]Output) {
	for _, k := range []OutputKind{OutputHLS, OutputHLSFMP4} {
		if o := outs[k]; o != nil {
			o.Close()
			delete(outs, k)
		}
	}
}

// Close 先取走本路全部输出，再在锁外注销直播源、停定时器和帧环，避免回调重入死锁。
func (m *Muxer) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	if m.releaseStat != nil {
		m.releaseStat()
	}
	close(m.done)
	live := m.live
	m.live = nil
	outs := m.outputs
	m.outputs = map[OutputKind]Output{}
	stop := m.stopTicker
	sender := m.sender
	m.mu.Unlock()
	closeHLSOutputs(outs)
	for _, src := range live {
		src.Unregister()
	}
	if sender != nil {
		sender.Close()
	}
	m.timerMu.Lock()
	m.cancelTimerLocked()
	m.timerMu.Unlock()
	if stop != nil {
		stop()
	}
	for _, k := range trackReadyOrder {
		if o := outs[k]; o != nil {
			o.Close()
		}
	}
	if r := m.ring.Load(); r != nil {
		r.Close()
	}
}
