package media

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/stat"
)

const (
	// ringMaxSize 是帧分发环的缓存条数上限，和官方 MultiMediaSourceMuxer 的 1024 一致。
	ringMaxSize = 1024
	// rtcReplayFrames 纯音频每帧都是一个 GOP，按 RTP 时间戳分批时需要上一帧和当前帧。
	rtcReplayFrames = 2
	// pointOnDemandSec 是区分点播和直播的阈值：时长大于它就当点播（时间戳原样输出）。
	pointOnDemandSec = 0.01
)

// MuxerConfig 是 Muxer 用到的 config.ini 配置和运行环境。
type MuxerConfig struct {
	stats *stat.Registry // 由媒体注册表设置，创建任何输出之前先登记。
	// Sink 是轨道等待配置（general.wait_*、unready_frame_cache），EnableAudio 由 Muxer 按转协议选项覆盖。
	Sink SinkConfig
	// DirectReaders 统计不经过输出工厂的直通读者，避免转协议无人观看时误关原始流。
	DirectReaders func() int
	// NoneReaderDelay 对应 general.streamNoneReaderDelayMS。
	NoneReaderDelay time.Duration
	// GopCache 对应 rtp_proxy.gop_cache：帧分发环缓存的 GOP 个数，小于 1 按 1 算。
	GopCache int
	// RTCAudio 表示实际提供 WebRTC 播放的来源需要上一音频帧。
	RTCAudio bool
	// DurationSec 是点播时长（秒），直播为 0。
	DurationSec float64
	// RecordApp 对应 record.appName：这个 app 下的流是 MP4 点播，无人观看时直接关闭，不发无人观看事件。
	RecordApp string
	// BroadcastPlayerCount 对应 general.broadcast_player_count_changed。
	BroadcastPlayerCount bool
	// PortRange 对应 rtp_proxy.port_range，RTP 外发分配本地端口时用。
	PortRange string
	// Clock、AfterFunc、Ticker 是时间相关的环境，为空时用真实时间；测试里替换成假的，免得靠 sleep 等结果。
	Clock     func() time.Time
	AfterFunc func(d time.Duration, f func()) (stop func() bool)
	Ticker    func(d time.Duration, f func()) (stop func())
}

// MuxerEvents 是 Muxer 对外发出的事件，都可以为空。
type MuxerEvents struct {
	// NoneReader 在直播流无人观看超过延迟后触发（官方的 on_stream_none_reader 广播），由 Hook 卡片接上。
	NoneReader func()
	// PlayerCountChanged 在观看人数变化时触发，仅当 BroadcastPlayerCount 为真。
	PlayerCountChanged func(tuple MediaTuple, total int)
	// CloseSource 关闭整条流（对应 MediaSource::close(false)），返回是否关闭了。
	CloseSource func() bool
	// AllTrackReady 在全部轨道就绪时触发。
	AllTrackReady func(tracks []Track)
	// OnSendRtpStopped 在某路 RTP 外发停止时触发，参数是流标识和 ssrc。
	OnSendRtpStopped func(tuple MediaTuple, ssrc, msg string, code int)
}

// EmitSendRtpStopped 通知外发停止事件，由 rtpsender 包在发送器关闭时调用。
func (m *Muxer) EmitSendRtpStopped(ssrc, msg string, code int) {
	if m.ev.OnSendRtpStopped != nil {
		m.ev.OnSendRtpStopped(m.tuple, ssrc, msg, code)
	}
}

// EnsureFrameRing 确保 GOP 帧环已创建，RTP 外开前需要先有环才能订阅。
func (m *Muxer) EnsureFrameRing() { m.ensureRing() }

// MuxerDelegate 是流的来源侧监听者（推流会话、拉流代理等），按顺序收到轨道、全部就绪和每一帧。
// 它还可以实现 TotalReaderCounter，用来接管总观看人数的统计。
type MuxerDelegate interface {
	AddTrack(t Track)
	AddTrackCompleted()
	InputFrame(f Frame)
}

// Muxer 是一路流的多协议输出调度：推流端把轨道和帧喂进 Sink()，Muxer 按 protocol.* 开关创建的各个
// Output 依次接收，并负责时间戳修正、GOP 缓存、平滑发送、观看人数汇总和无人观看的处理。
// 各协议输出本身由各自的功能实现，通过 OutputFactory 接入。
type Muxer struct {
	releaseStat func()
	tuple       MediaTuple
	cfg         MuxerConfig
	ev          MuxerEvents
	factories   map[OutputKind]OutputFactory
	sink        *Sink

	recordMu sync.Mutex             // 串行开关动态输出，避免重复创建同一份切片或直播源。
	live     map[OutputKind]*Source // 只保存动态登记的直播容器，自动登记的由推流端回收。
	mu       sync.RWMutex
	opt      ProtocolOption
	outputs  map[OutputKind]Output
	delegate MuxerDelegate
	origin   Origin
	closed   bool
	done     chan struct{} // 让还没有订阅帧的延时任务在关流时退出。
	sender   SenderController
	probe    *frameProbe // 和关闭状态共用 mu，避免采样跨过关流边界。

	stampMu      sync.Mutex
	stamps       map[int]*Stamp
	order        []int                   // 轨道就绪的先后顺序
	gbRTSPSource atomic.Bool             // 仅PS来源可能拥有独立RTSP零起点时戳。
	gbRTSPStamps map[int]gbRTSPZeroStamp // stampMu 保护，仅可靠GB来源按需创建。

	frameMu        sync.Mutex // 保护 videoKey，并保证写环的顺序
	ringMu         sync.Mutex // 保护环的创建
	ring           atomic.Pointer[ring.Ring[FrameRef]]
	videoKey       bool
	historyInvalid bool        // 丢包后直到真实随机访问帧恢复，禁止冷启动重放。
	haveVideo      atomic.Bool // 是否有视频轨道；不能在 Sink 回调里问 Sink，所以自己记
	paced          *pacedSender
	stopTicker     func()
	timerMu        sync.Mutex
	stopTimer      func() bool
	enabledMu      sync.Mutex
	enabled        bool
	lastEnabled    time.Time
}

// NewMuxer 把复用器的计数绑定到发布对象，多个协议输出和断线续推仍然只算一次。
func (r *Registry) NewMuxer(tuple MediaTuple, opt ProtocolOption, factories map[OutputKind]OutputFactory, cfg MuxerConfig, ev MuxerEvents) *Muxer {
	if r != nil {
		cfg.stats = r.Stats
	}
	return NewMuxer(tuple, opt, factories, cfg, ev)
}

// NewMuxer 按转协议选项创建一路流的调度器：stream_replace 非空时替换流名，
// 按 enable_* 开关用工厂创建各路输出，并设置音频相关选项和最大轨道数。
func NewMuxer(tuple MediaTuple, opt ProtocolOption, factories map[OutputKind]OutputFactory, cfg MuxerConfig, ev MuxerEvents) *Muxer {
	if opt.StreamReplace != "" {
		tuple.Stream = opt.StreamReplace
	}
	cfg = fillMuxerEnv(cfg)
	cfg.RTCAudio = cfg.RTCAudio && opt.EnableRTSP
	cfg.Sink.EnableAudio = opt.EnableAudio
	m := &Muxer{
		releaseStat: cfg.stats.Track(stat.MultiMediaSourceMuxer),
		tuple:       tuple, cfg: cfg, ev: ev, factories: factories, opt: opt,
		outputs: map[OutputKind]Output{},
		done:    make(chan struct{}),
		stamps:  map[int]*Stamp{},
	}
	m.sink = NewSink(cfg.Sink, SinkHandler{
		OnTrackReady: m.onTrackReady, OnAllTrackReady: m.onAllTrackReady, OnFrame: m.onFrame,
	}, cfg.Clock)
	m.sink.SetMuteAudio(opt.AddMuteAudio)
	if err := m.sink.SetMaxTrackCount(int(opt.MaxTrack)); err != nil {
		slog.Warn("设置最大轨道数失败", "stream", tuple.Stream, "err", err)
	}
	for _, k := range enableKinds(opt) {
		m.outputs[k] = m.create(k, opt)
	}
	return m
}

// fillMuxerEnv 给没有指定的时间环境补上真实时间的实现。
func fillMuxerEnv(cfg MuxerConfig) MuxerConfig {
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.AfterFunc == nil {
		cfg.AfterFunc = func(d time.Duration, f func()) func() bool {
			return time.AfterFunc(d, f).Stop
		}
	}
	if cfg.Ticker == nil {
		cfg.Ticker = realTicker
	}
	cfg.GopCache = max(cfg.GopCache, 1)
	return cfg
}

// realTicker 用真实的 time.Ticker 周期调用 f，返回停止函数。
func realTicker(d time.Duration, f func()) func() {
	t := time.NewTicker(d)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-t.C:
				f()
			case <-done:
				return
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { t.Stop(); close(done) }) }
}

// enableKinds 返回选项里打开的输出类型。
func enableKinds(o ProtocolOption) []OutputKind {
	var out []OutputKind
	for _, p := range []struct {
		on   bool
		kind OutputKind
	}{
		{o.EnableRTMP, OutputRTMP},
		{o.EnableRTSP, OutputRTSP},
		{o.EnableHLS, OutputHLS},
		{o.EnableHLSFMP4, OutputHLSFMP4},
		{o.EnableMP4, OutputMP4},
		{o.EnableTS, OutputTS},
		{o.EnableFMP4, OutputFMP4},
	} {
		if p.on {
			out = append(out, p.kind)
		}
	}
	return out
}

// create 用工厂创建一路输出；没有登记工厂或工厂返回 nil 时返回 nil（nil 接口，不留「有类型的空指针」）。
func (m *Muxer) create(k OutputKind, opt ProtocolOption) Output {
	f := m.factories[k]
	if f == nil {
		return nil
	}
	o := f(m.tuple, opt)
	if o == nil {
		return nil
	}
	if a, ok := o.(MuxerAttacher); ok {
		a.AttachMuxer(m)
	}
	return o
}

// Sink 返回接收推流轨道和帧的入口，推流端（Publisher 或各协议的推流会话）往里喂数据。
func (m *Muxer) Sink() *Sink { return m.sink }

// Tuple 返回流标识（已套用 stream_replace）。
func (m *Muxer) Tuple() MediaTuple { return m.tuple }

// Option 返回当前转协议选项的副本。
func (m *Muxer) Option() ProtocolOption {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.opt
}

// SetDelegate 设置来源侧监听者。
func (m *Muxer) SetDelegate(d MuxerDelegate) {
	m.mu.Lock()
	m.delegate = d
	m.mu.Unlock()
}

// SetOrigin 设置流的来源（推流会话、拉流代理等）。各输出登记自己的流时用它作为来源信息，没设置时是未知来源。
func (m *Muxer) SetOrigin(o Origin) {
	m.mu.Lock()
	m.origin = o
	_, ps := o.(interface{ SupportsPSRTSPZeroStamp() bool })
	m.gbRTSPSource.Store(o != nil && o.Type() == OriginRTPPush && ps)
	m.mu.Unlock()
}

// Origin 返回流的来源，没有设置时为 nil。
func (m *Muxer) Origin() Origin {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.origin
}

// Tracks 返回流的轨道，ready 为真时只要已就绪的。
func (m *Muxer) Tracks(ready bool) []Track { return m.sink.Tracks(ready) }

// snapshot 按给定顺序取出当前存在的输出，之后不再持锁，避免输出回调到 Muxer 时死锁。
func (m *Muxer) snapshot(order []OutputKind) []Output {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Output
	for _, k := range order {
		if o := m.outputs[k]; o != nil {
			out = append(out, o)
		}
	}
	return out
}

// getDelegate 返回来源侧监听者。
func (m *Muxer) getDelegate() MuxerDelegate {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.delegate
}

// SetDurationSec 只在写入首轨和登记来源前设置，保证音视频都沿用文件时间轴。
func (m *Muxer) SetDurationSec(seconds float64) { m.cfg.DurationSec = seconds }

// DurationSec 让播放协议读取文件原始时长，直播沿用零值。
func (m *Muxer) DurationSec() float64 { return m.cfg.DurationSec }

// onTrackReady 在一条轨道就绪时按固定顺序交给各输出，并登记这条轨道的时间戳修正器。
func (m *Muxer) onTrackReady(t Track) {
	index := TrackIndex(t)
	m.stampMu.Lock()
	st := NewStamp()
	if m.cfg.DurationSec > pointOnDemandSec {
		st.SetPlayback(true)
	}
	m.stamps[index] = st
	if t.Codec().TrackType() == TrackVideo {
		m.haveVideo.Store(true)
	}
	m.order = append(m.order, index)
	m.stampMu.Unlock()
	for _, o := range m.snapshot(trackReadyOrder) {
		o.AddTrack(t)
	}
	if d := m.getDelegate(); d != nil {
		d.AddTrack(t)
	}
}

// onAllTrackReady 在全部轨道就绪时通知各输出、建立 GOP 缓存、让其余轨道的时间戳向「第一个」对齐。
// 官方用无序表遍历，表里「第一个」恰好是最后就绪的那条轨道，这里照此取最后就绪的轨道做基准。
func (m *Muxer) onAllTrackReady(tracks []Track) {
	if m.opt.PacedSenderMS > 0 {
		m.paced = newPacedSender(m.cfg.Clock, m.dispatch)
	}
	for _, o := range m.snapshot(completedOrder) {
		o.AddTrackCompleted()
	}
	if m.ev.AllTrackReady != nil {
		m.ev.AllTrackReady(tracks)
	}
	m.ensureRing()
	m.syncStamps()
	if d := m.getDelegate(); d != nil {
		d.AddTrackCompleted()
	}
}

// syncStamps 让其余轨道的时间戳修正器向最后就绪的那条同步一次。
func (m *Muxer) syncStamps() {
	m.stampMu.Lock()
	defer m.stampMu.Unlock()
	if len(m.order) < 2 {
		return
	}
	first := m.stamps[m.order[len(m.order)-1]]
	for _, index := range m.order[:len(m.order)-1] {
		m.stamps[index].SyncTo(first, 1)
	}
}

// onFrame 先采样 Sink 输出的原始帧，按 modify_stamp 修正时间戳后直接分发或交给平滑发送器。
func (m *Muxer) onFrame(f Frame) {
	m.CollectProbeFrame(f)
	if m.opt.ModifyStamp != ModifyStampOff {
		f = m.reviseStamp(f)
	}
	if p := m.paced; p != nil {
		if p.input(f) {
			m.startPacedTicker()
		}
		return
	}
	m.dispatch(f)
}

// reviseStamp 用这个轨道自己的修正器改写帧的 dts、pts。
func (m *Muxer) reviseStamp(f Frame) Frame {
	m.stampMu.Lock()
	st := m.stamps[f.TrackIndex()]
	m.stampMu.Unlock()
	if st == nil {
		return f
	}
	pts := int64(f.PTS)
	if pts == 0 {
		pts = int64(f.DTS)
	}
	dts, pts := st.Revise(int64(f.DTS), pts, m.opt.ModifyStamp == ModifyStampSystem)
	if m.gbRTSPSource.Load() && m.opt.ModifyStamp == ModifyStampRelative && m.opt.EnableRTSP {
		f.rtspOffset = m.gbRTSPStampOffset(f.TrackIndex(), f.DTS, uint64(dts))
	}
	f.DTS, f.PTS = uint64(dts), uint64(pts)
	return f
}

// startPacedTicker 在收到第一帧时启动平滑发送的定时器。
func (m *Muxer) startPacedTicker() {
	d := time.Duration(m.opt.PacedSenderMS) * time.Millisecond
	stop := m.cfg.Ticker(d, m.paced.tick)
	m.mu.Lock()
	m.stopTicker = stop
	m.mu.Unlock()
}

// dispatch 把一帧按固定顺序交给各输出和来源侧监听者，再写进 GOP 缓存环。
func (m *Muxer) dispatch(f Frame) {
	// 缓存重放与挂接录像必须落在两帧之间，否则一个视频帧的多个切片可能只写入后半段。
	m.frameMu.Lock()
	defer m.frameMu.Unlock()
	for _, o := range m.snapshot(frameOrder) {
		o.InputFrame(f)
	}
	if d := m.getDelegate(); d != nil {
		d.InputFrame(f)
	}
	m.writeRing(f)
}

// writeRing 把帧写进 GOP 缓存环：视频在遇到配置帧或关键帧时标记 GOP 开始（连续的只标第一个，
// 可丢弃的帧不更新状态）；没有视频时每帧都标成关键帧，等于关掉 GOP 缓存。
func (m *Muxer) writeRing(f Frame) {
	r := m.ring.Load()
	if r == nil {
		return
	}
	if f.Codec.TrackType() != TrackVideo {
		r.Write(FrameRef{frame: &f}, !m.haveVideo.Load())
		return
	}
	if m.historyInvalid && f.IsRandomAccess() {
		m.historyInvalid = false
	}
	key := f.IsKey() || f.IsConfig()
	r.Write(FrameRef{frame: &f}, key && !m.videoKey)
	if !f.IsDroppable() {
		m.videoKey = key
	}
}

// ensureRing 在需要时创建 GOP 缓存环。环里订阅者数量变化会触发观看人数检查；
// 环创建时的那次「0 个订阅者」回调不算变化，忽略掉。
func (m *Muxer) ensureRing() *ring.Ring[FrameRef] {
	m.ringMu.Lock()
	defer m.ringMu.Unlock()
	if r := m.ring.Load(); r != nil {
		return r
	}
	var created atomic.Bool
	limit := m.cfg.GopCache
	if m.cfg.RTCAudio && !m.haveVideo.Load() {
		limit = max(limit, rtcReplayFrames)
	}
	r := ring.New[FrameRef](ringMaxSize, limit, func(int) {
		if created.Load() {
			m.OnReaderChanged(nil, m.TotalReaders())
		}
	})
	created.Store(true)
	m.ring.Store(r)
	return r
}

// IsLive 优先看媒体时长，也识别只标记来源的文件点播，避免停帧时按直播超时关闭录像。
func (m *Muxer) IsLive() bool {
	origin := m.Origin()
	return m.cfg.DurationSec < pointOnDemandSec && (origin == nil || origin.Type() != OriginMP4VOD)
}

// Done 在关流时关闭，让延时任务等待期间不用占用读者名额。
func (m *Muxer) Done() <-chan struct{} { return m.done }

// Subscribe 订阅帧（含最近的 GOP 缓存），用于 RTP 推送、GB28181 转发等；订阅者数量会计入总观看人数。
func (m *Muxer) Subscribe(opts ring.SubOptions) *ring.Subscriber[FrameRef] {
	if m.cfg.RTCAudio && (opts.MaxGop <= 0 || opts.MaxGop > m.cfg.GopCache) {
		opts.MaxGop = m.cfg.GopCache
	}
	return m.ensureRing().Subscribe(opts)
}

// RTSPReplayGOPs 返回 RTSP 直播订阅现行的回放 GOP 数量，供共享转封装缓存沿用。
func (m *Muxer) RTSPReplayGOPs() int {
	if m.Option().RTSPDemand {
		return 1
	}
	if m.cfg.RTCAudio && !m.haveVideo.Load() {
		return rtcReplayFrames
	}
	return m.cfg.GopCache
}

// SubscribeLive 只给按需直播输出设置回放组，让其他协议、录像和 RTP 外发继续使用完整缓存。
func (m *Muxer) SubscribeLive(schema string) *ring.Subscriber[FrameRef] {
	opt := m.Option()
	opts := ring.SubOptions{MaxGop: 1}
	switch schema {
	case SchemaRTSP:
		if !opt.RTSPDemand {
			return m.SubscribeRTP()
		}
		opts.DemandGroup = schema
		if m.rtspColdOriginAllowed() {
			return m.subscribeRTSPColdHistory(opts)
		}
	case SchemaTS:
		if opt.TSDemand {
			opts.DemandGroup = schema
		}
	case SchemaFMP4:
		if opt.FMP4Demand {
			opts.DemandGroup = schema
		}
	}
	return m.Subscribe(opts)
}

// SubscribeRTP 在纯音频源上回放两个相邻时间戳，让播放器按 RTP 整帧合批的时机发出上一帧。
func (m *Muxer) SubscribeRTP() *ring.Subscriber[FrameRef] {
	if m.cfg.RTCAudio && !m.haveVideo.Load() {
		return m.ensureRing().Subscribe(ring.SubOptions{MaxGop: rtcReplayFrames})
	}
	return m.Subscribe(ring.SubOptions{})
}

// ResetTracks 清掉轨道状态（重新推流时用），并通知各输出。
func (m *Muxer) ResetTracks() {
	m.sink.ResetTracks()
	m.mu.Lock()
	stop := m.stopTicker
	m.stopTicker = nil
	m.mu.Unlock()
	if stop != nil {
		stop()
		// 等待正在发送的旧帧完成，再清除尚未到期的帧。
		m.paced.mu.Lock()
		m.paced.cache = nil
		m.paced.mu.Unlock()
	}
	m.stampMu.Lock()
	clear(m.stamps)
	m.gbRTSPStamps = nil
	m.order = nil
	m.stampMu.Unlock()
	m.frameMu.Lock()
	if r := m.ring.Load(); r != nil {
		r.ClearCache()
	}
	m.videoKey = false
	m.historyInvalid = false
	m.frameMu.Unlock()
	m.haveVideo.Store(false)
	for _, o := range m.snapshot(trackReadyOrder) {
		o.ResetTracks()
	}
}

// SenderController 由外发模块实现，媒体源只负责在关闭前停止它，避免互相导入。
type SenderController interface {
	Close()
	WaitWritable(cancel <-chan struct{}) bool
}

// WaitSender 只等待显式要求限速的外发，等网络时不占用媒体源的锁，让停止请求可以唤醒收流。
func (m *Muxer) WaitSender(cancel <-chan struct{}) bool {
	m.mu.Lock()
	sender := m.sender
	m.mu.Unlock()
	return sender == nil || sender.WaitWritable(cancel)
}

// SenderController 让同一媒体源复用一个控制器，已关闭的源不再接受新连接。
func (m *Muxer) SenderController(create func() SenderController) SenderController {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sender == nil {
		m.sender = create()
		if m.closed {
			m.sender.Close()
		}
	}
	return m.sender
}
