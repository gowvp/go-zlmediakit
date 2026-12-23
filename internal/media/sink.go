package media

import (
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// defaultMaxTracks 是默认等待的轨道数：一路视频加一路音频，和官方 MediaSink 的初值一致。
const defaultMaxTracks = 2

// ErrNoValidTrack 表示等待结束时没有任何一路轨道收到过数据且已经就绪（官方抛 "no vaild track data" 并断开推流）。
var ErrNoValidTrack = errors.New("media: no vaild track data")

// SinkConfig 是轨道就绪等待用到的配置，来自 config.ini 的 general 章节。
type SinkConfig struct {
	// WaitTrackReady 对应 general.wait_track_ready_ms：自第一条轨道加入起最多等这么久，超时后只带已就绪的轨道。
	WaitTrackReady time.Duration
	// WaitAddTrack 对应 general.wait_add_track_ms：只有一条轨道时，再等这么久看有没有补轨。
	WaitAddTrack time.Duration
	// WaitAudioData 对应 general.wait_audio_track_data_ms：音频轨道超过这么久没有数据就丢掉它。
	WaitAudioData time.Duration
	// UnreadyFrameCache 对应 general.unready_frame_cache：未就绪期间每条轨道最多缓存的帧数。
	UnreadyFrameCache int
	// EnableAudio 为假时，音频轨道一律拒绝；同时只有一条轨道时不再等补轨。
	EnableAudio bool
}

// SinkHandler 是 Sink 的出口，所有回调都在调用 Sink 方法的 goroutine 里同步执行，回调里不能再调用同一个 Sink 的方法。
type SinkHandler struct {
	// OnTrackReady 在某条轨道第一次收到数据并且就绪时调用，可以为 nil。
	OnTrackReady func(Track)
	// OnAllTrackReady 在所有轨道就绪（或等待超时）时调用一次，参数是最终保留的轨道，可以为 nil。
	OnAllTrackReady func([]Track)
	// OnFrame 在所有轨道就绪之后，每一帧轨道转发出来的数据都交给它，可以为 nil。
	OnFrame func(Frame)
}

// sinkTrack 是 Sink 里的一条轨道，got 表示是否收到过这条轨道的数据。
type sinkTrack struct {
	track Track
	typ   TrackType
	got   bool
	// readyCalled 表示 OnTrackReady 已经调用过。
	readyCalled bool
	// readyAt 是 OnTrackReady 调用的时刻，RTSP 描述按它给轨道编号。
	readyAt time.Time
}

// Sink 等所有轨道就绪后再把帧往下游发：就绪之前的帧按轨道缓存，就绪后按到达顺序补发。
// 同一个 Sink 的所有方法互相串行（内部有锁），可以被多个 goroutine 调用。
type Sink struct {
	mu      sync.Mutex
	cfg     SinkConfig
	h       SinkHandler
	clock   func() time.Time
	started time.Time
	tracks  []*sinkTrack
	// view 是 tracks 的只读副本，每次轨道增减后更新。不要求就绪状态的 Tracks 不加锁读它，
	// 这样全部就绪、轨道就绪的回调里（登记流并立刻生成通知）也能读到轨道，不会和持锁的调用方死锁。
	view   atomic.Pointer[[]*sinkTrack]
	unread map[int][]Frame
	// 就绪后按首次缓存的逆序回放，每个基本流独占一份缓存。
	unreadOrder []int
	// 补静音只跟随第一条送来视频帧的轨道，避免不同视频的时钟相互干扰。
	muteVideo             *sinkTrack
	maxTrack              int
	allReady              bool
	onlyAudio, audioAdded bool
	haveVideo             bool
	// muteAudio 为真（默认）时，全部就绪后如果有视频、没有音频，补一路静音 AAC。
	muteAudio bool
	// mute 是补出来的静音音轨，没有补时为 nil。
	mute *MuteAudio
}

// NewSink 创建等待器。clock 为 nil 时用系统时钟；测试传入可控的时钟，避免固定 sleep。
func NewSink(cfg SinkConfig, h SinkHandler, clock func() time.Time) *Sink {
	if clock == nil {
		clock = time.Now
	}
	s := &Sink{cfg: cfg, h: h, clock: clock, started: clock(), unread: map[int][]Frame{}, maxTrack: defaultMaxTracks, muteAudio: true}
	s.publishView()
	return s
}

// elapsed 返回自上一次重置计时（加入轨道或 ResetTracks）以来的时间。
func (s *Sink) elapsed() time.Duration { return s.clock().Sub(s.started) }

// SetOnlyAudio 设置只要音频：非音频轨道一律拒绝，音频轨道一到就绪就算全部就绪；
// 同时打开音频并关闭静音补音轨，和官方 setOnlyAudio 一致。
func (s *Sink) SetOnlyAudio() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onlyAudio = true
	s.cfg.EnableAudio = true
	s.muteAudio = false
}

// SetEnableAudio 设置是否接受音频轨道。
func (s *Sink) SetEnableAudio(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.EnableAudio = on
}

// SetMuteAudio 设置有视频、没有音频时是否补一路静音 AAC（对应 protocol.add_mute_audio）。
func (s *Sink) SetMuteAudio(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.muteAudio = on
}

// AddTrack 加入一条轨道，返回是否被接受。被拒绝的情况和官方一致：只要音频时拒绝非音频、
// 禁用音频时拒绝音频、所有轨道已就绪（来得太晚）、轨道数已满、同索引轨道已存在。
func (s *Sink) AddTrack(t Track) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	typ := t.Codec().TrackType()
	switch {
	case s.onlyAudio && typ != TrackAudio,
		!s.cfg.EnableAudio && typ == TrackAudio,
		s.allReady,
		len(s.tracks) >= s.maxTrack,
		s.find(TrackIndex(t)) != nil:
		return false
	}
	s.tracks = append(s.tracks, &sinkTrack{track: t, typ: typ})
	s.publishView()
	s.started = s.clock()
	if typ == TrackAudio {
		s.audioAdded = true
	}
	return true
}

// find 按索引匹配一条轨道，默认上限只有两条，直接遍历即可。
func (s *Sink) find(index int) *sinkTrack {
	for _, st := range s.tracks {
		if TrackIndex(st.track) == index {
			return st
		}
	}
	return nil
}

// AddTrackCompleted 声明轨道已经加完：以当前轨道数作为需要等待的轨道数，到齐就立即就绪。
func (s *Sink) AddTrackCompleted() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.tracks) == 0 {
		return nil
	}
	return s.setMax(len(s.tracks))
}

// SetMaxTrackCount 设置需要等待的轨道数（至少 1）；已经全部就绪后设置无效。
func (s *Sink) SetMaxTrackCount(n int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setMax(n)
}

// setMax 是 SetMaxTrackCount 的内部版本，调用者已持锁。
func (s *Sink) setMax(n int) error {
	if s.allReady {
		return nil
	}
	s.maxTrack = max(n, 1)
	return s.check()
}

// ResetTracks 清空所有轨道和缓存，回到刚创建的状态（用于推流重连换轨道）。
func (s *Sink) ResetTracks() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.audioAdded, s.haveVideo, s.allReady = false, false, false
	s.mute, s.muteVideo = nil, nil
	s.started = s.clock()
	s.tracks = nil
	s.publishView()
	s.unread = map[int][]Frame{}
	s.unreadOrder = nil
}

// AllTrackReady 返回是否已经全部就绪。
func (s *Sink) AllTrackReady() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.allReady
}

// HaveVideo 返回就绪后的轨道里有没有视频。
func (s *Sink) HaveVideo() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.haveVideo
}

// Tracks 返回当前轨道；readyOnly 为真时只返回已就绪的。顺序和官方 getTracks 一致：
// 按加入的逆序返回，与官方默认容量下的音视频和双音轨实测一致。readyOnly 为假时读只读副本、不加锁，回调里也能调用。
func (s *Sink) Tracks(readyOnly bool) []Track {
	if !readyOnly {
		return s.listTracks(*s.view.Load(), false)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listTracks(s.tracks, true)
}

// listTracks 把轨道按加入的逆序列出；readyOnly 为真时跳过没就绪的，调用方要保证读就绪状态是安全的（持锁）。
func (s *Sink) listTracks(list []*sinkTrack, readyOnly bool) []Track {
	var out []Track
	for _, st := range slices.Backward(list) {
		if readyOnly && !st.track.Ready() {
			continue
		}
		out = append(out, st.track)
	}
	return out
}

// publishView 在轨道列表变化后发布只读副本，调用方持有 mu。
func (s *Sink) publishView() {
	view := slices.Clone(s.tracks)
	s.view.Store(&view)
}

// trackList 是 Tracks 的内部版本，调用者已持锁。
func (s *Sink) trackList(readyOnly bool) []Track {
	var out []Track
	for _, st := range s.sorted() {
		if readyOnly && !st.track.Ready() {
			continue
		}
		out = append(out, st.track)
	}
	return out
}

// sorted 返回按类型编号排序的轨道副本，让回调顺序稳定。
func (s *Sink) sorted() []*sinkTrack {
	out := slices.Clone(s.tracks)
	slices.SortStableFunc(out, func(a, b *sinkTrack) int { return int(a.typ) - int(b.typ) })
	return out
}

// InputFrame 输入一帧。没有对应轨道的帧返回 (false, nil)；返回 error 表示等待结束时没有任何有效轨道。
func (s *Sink) InputFrame(f Frame) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.input(f)
}

// InputDecodedFrame 接收已经通过对应轨道 Input 的帧。首次接收只缓存和检查就绪，避免重复解码和计数；
// 当所有轨道齐备时，仍由 emit 把缓存逐帧回放给轨道，和普通输入走同一个就绪流程。
func (s *Sink) InputDecodedFrame(f Frame) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.find(f.TrackIndex())
	if st == nil || st.track.Codec() != f.Codec {
		return nil
	}
	st.got = true
	s.forward(f)
	s.followMute(st, f)
	return s.check()
}

// input 是 InputFrame 的内部版本：标记轨道收到过数据，交给轨道处理，转发或缓存产出的帧，再检查是否就绪。
func (s *Sink) input(f Frame) (bool, error) {
	st := s.find(f.TrackIndex())
	if st == nil || st.track.Codec() != f.Codec {
		return false, nil
	}
	st.got = true
	out, err := st.track.Input(f)
	for _, o := range out {
		o.Index = f.Index // 拆出的 NAL 和补发的配置帧也属于输入轨道。
		s.forward(o)
	}
	s.followMute(st, f)
	if cerr := s.check(); cerr != nil {
		return err == nil, cerr
	}
	return err == nil, nil
}

// forward 把轨道产出的一帧往下游发；还没全部就绪时先缓存，缓存超过上限就整条轨道清空重来。
func (s *Sink) forward(f Frame) {
	if s.allReady {
		if s.h.OnFrame != nil {
			s.h.OnFrame(f)
		}
		return
	}
	index := f.TrackIndex()
	q, seen := s.unread[index]
	if !seen {
		s.unreadOrder = append(s.unreadOrder, index)
	}
	if len(q) > s.cfg.UnreadyFrameCache {
		q = nil
	}
	s.unread[index] = append(q, f)
}

// check 是就绪判断：先通知刚就绪的轨道，再丢弃长时间没数据的音频，最后判断是否可以宣布全部就绪。
func (s *Sink) check() error {
	if !s.allReady {
		s.notifyReady()
	}
	s.dropIdleAudio()
	if s.allReady {
		return nil
	}
	if s.shouldEmit() {
		return s.emit()
	}
	return nil
}

// notifyReady 对每条收到过数据并且就绪的轨道各通知一次。
func (s *Sink) notifyReady() {
	for _, st := range s.sorted() {
		if st.got && !st.readyCalled && st.track.Ready() {
			st.readyCalled, st.readyAt = true, s.clock()
			if s.h.OnTrackReady != nil {
				s.h.OnTrackReady(st.track)
			}
		}
	}
}

// dropIdleAudio 在需要等多条轨道时，丢弃超过 WaitAudioData 仍没有数据的音频轨道，并把等待数减一。
func (s *Sink) dropIdleAudio() {
	if s.maxTrack <= 1 {
		return
	}
	s.tracks = slices.DeleteFunc(s.tracks, func(st *sinkTrack) bool {
		drop := st.typ == TrackAudio && s.elapsed() > s.cfg.WaitAudioData && !st.got
		if drop {
			s.maxTrack--
		}
		return drop
	})
	s.publishView()
}

// shouldEmit 判断是否该宣布全部就绪：等待超时；所有已加入的轨道都就绪过并且数量够；
// 只要音频且音频已加入；只有一条轨道且等补轨超时（或禁用了音频）。
func (s *Sink) shouldEmit() bool {
	if s.elapsed() > s.cfg.WaitTrackReady {
		return true
	}
	for _, st := range s.tracks {
		if !st.readyCalled {
			return false
		}
	}
	switch {
	case s.onlyAudio && s.audioAdded:
		return true
	case len(s.tracks) == s.maxTrack:
		return true
	}
	return len(s.tracks) == 1 && (s.elapsed() > s.cfg.WaitAddTrack || !s.cfg.EnableAudio)
}

// emit 宣布全部就绪：丢掉没数据或没就绪的轨道，通知上游，再把缓存的帧按轨道顺序重新输入。
// 一条有效轨道都没有时返回 ErrNoValidTrack。
func (s *Sink) emit() error {
	s.tracks = slices.DeleteFunc(s.tracks, func(st *sinkTrack) bool { return !st.got || !st.track.Ready() })
	s.publishView()
	if len(s.tracks) == 0 {
		return ErrNoValidTrack
	}
	if s.muteAudio {
		s.addMuteTrack()
	}
	s.allReady = true
	s.haveVideo = slices.ContainsFunc(s.tracks, func(st *sinkTrack) bool { return st.typ == TrackVideo })
	if s.h.OnAllTrackReady != nil {
		s.h.OnAllTrackReady(s.trackList(false))
	}
	pending := s.unread
	order := s.unreadOrder
	s.unread = map[int][]Frame{}
	s.unreadOrder = nil
	for _, index := range slices.Backward(order) {
		if s.find(index) == nil {
			continue
		}
		for _, f := range pending[index] {
			if _, err := s.input(f); err != nil {
				return err
			}
		}
	}
	return nil
}

// addMuteTrack 在没有音频轨道（且允许音频）时补一路静音 AAC，并像普通轨道一样通知「轨道就绪」。
func (s *Sink) addMuteTrack() {
	if !s.cfg.EnableAudio || slices.ContainsFunc(s.tracks, func(st *sinkTrack) bool { return st.typ == TrackAudio }) {
		return
	}
	m, err := NewMuteAudio()
	if err != nil {
		return // 固定配置不会失败，防御性处理
	}
	s.mute = m
	t := m.Track()
	s.tracks = append(s.tracks, &sinkTrack{track: t, typ: TrackAudio, got: true, readyCalled: true, readyAt: s.clock()})
	s.publishView()
	if s.h.OnTrackReady != nil {
		s.h.OnTrackReady(t)
	}
}

// MuteTrack 返回补出来的静音音轨，没补时返回 nil。转协议的流把静音音轨交给复用器管理，
// 查询轨道和生成播放描述时需要把它一并列出。
func (s *Sink) MuteTrack() Track {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mute == nil {
		return nil
	}
	return s.mute.Track()
}

// followMute 在补了静音音轨时，让第一条送来视频帧的轨道带着静音一起走：帧经过轨道处理的输入和已解包的输入
// 两条路径都要补，否则直通来源（如 RTMP）的复用器收不到静音帧；调用方须持有 s.mu。
func (s *Sink) followMute(st *sinkTrack, f Frame) {
	if s.mute == nil || st.typ != TrackVideo {
		return
	}
	if s.muteVideo == nil {
		s.muteVideo = st
	}
	if s.muteVideo == st {
		s.feedMute(f)
	}
}

// feedMute 每收到一帧视频，就让静音音轨按它的 dts 补静音，补出的帧像普通音频帧一样往下游发。
func (s *Sink) feedMute(v Frame) {
	for _, o := range s.mute.Feed(v.DTS) {
		s.forward(o)
	}
}
