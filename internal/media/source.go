package media

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/stat"
)

const (
	// speedMinInterval 是码率两次重新计算之间的最短间隔：不到这个时间就返回上次的结果。
	speedMinInterval = time.Second
	// speedFlushBytes 是累计字节数超过多少就提前重新计算一次码率（1MB）。
	speedFlushBytes = 1024 * 1024
	// unknownLossRate 是不支持丢包率统计时的返回值，和官方一致。
	unknownLossRate = -1
)

// OriginType 是流的来源类型，数值和官方 originType 一致。
type OriginType uint8

const (
	OriginUnknown    OriginType = iota // 未知
	OriginRTMPPush                     // RTMP 推流
	OriginRTSPPush                     // RTSP 推流
	OriginRTPPush                      // RTP 推流（GB28181 等）
	OriginPull                         // 拉流代理
	OriginFFmpegPull                   // FFmpeg 拉流代理
	OriginMP4VOD                       // MP4 点播
	OriginDeviceChn                    // 设备通道（本进程内部推送）
	OriginRTCPush                      // WebRTC 推流
	OriginSRTPush                      // SRT 推流
)

// originTypeNames 是 originTypeStr 的文字，下标就是 OriginType 的数值。
var originTypeNames = [...]string{"unknown", "rtmp_push", "rtsp_push", "rtp_push", "pull", "ffmpeg_pull", "mp4_vod", "device_chn", "rtc_push", "srt_push"}

// String 返回 originTypeStr 的文字；超出范围的值和官方一样返回 "unknown"。
func (t OriginType) String() string {
	if int(t) >= len(originTypeNames) {
		return originTypeNames[OriginUnknown]
	}
	return originTypeNames[t]
}

// SockInfo 是一条连接的两端信息，对应接口里的 originSock。
type SockInfo struct {
	PeerIP     string
	PeerPort   uint16
	LocalIP    string
	LocalPort  uint16
	Identifier string
}

// Origin 是流的来源：推流会话、拉流代理、MP4 点播、RTP 收流各自实现。
// 只有 Type、URL、Sock、Close 是必须的；拖动、暂停、倍速、总观看数、丢包率、轨道和录制状态这类
// 并不是每种来源都有的能力，用下面的可选接口表示，没实现时用官方的默认值。
type Origin interface {
	// Type 返回来源类型。
	Type() OriginType
	// URL 返回来源地址（拉流地址或文件路径）；返回空串表示用流自己的地址。
	URL() string
	// Sock 返回来源连接信息，没有连接（比如内部推送）时返回 nil。
	Sock() *SockInfo
	// Close 关闭这路流，返回是否成功触发了关闭。
	Close() bool
}

// Seeker 是支持拖动进度的来源（MP4 点播）。
type Seeker interface{ Seek(stamp uint32) bool }

// Pauser 是支持暂停和恢复的来源。
type Pauser interface{ Pause(pause bool) bool }

// SpeedSetter 是支持倍速播放的来源。
type SpeedSetter interface{ SetSpeed(speed float32) bool }

// TotalReaderCounter 汇总所有协议的观看人数；没实现时只用流自己记的人数。
type TotalReaderCounter interface{ TotalReaders() int }

// LossRater 返回某类轨道的丢包率，没有统计时返回 -1。
type LossRater interface{ LossRate(t TrackType) float32 }

// RegistLossRater 由注册通知里带 loss 的来源实现。官方在流所属线程里生成注册通知才有 loss，
// WebRTC 推流在收到第一个包、还没统计它时就发出通知，只有来源自己知道这个时序，所以由来源提供取值；
// 读取的同时也会开始下一个统计区间。RegistLoss 为假时通知里不带 loss。
type RegistLossRater interface {
	RegistLoss() bool
	RegistLossRate(t TrackType, schema string) float32
}

// SubscribeRTP 让不同协议的推流共用同一份帧缓存。来源还没有复用器时，播放端不会建立空订阅。
func (s *Source) SubscribeRTP() *ring.Subscriber[FrameRef] {
	mux, err := MuxerFromSource(s)
	if err != nil {
		return nil
	}
	return mux.SubscribeRTP()
}

// TrackProvider 返回流的轨道，ready 为真时只要已就绪的。
type TrackProvider interface{ Tracks(ready bool) []Track }

// RecordKind 是录制类型。
type RecordKind int

const (
	RecordHLS RecordKind = iota // 录制 HLS
	RecordMP4                   // 录制 MP4
)

// RecordState 返回某种录制是否在进行。
type RecordState interface{ IsRecording(kind RecordKind) bool }

// MuxerProvider 返回这路流背后的 Muxer：推流进来的各协议流共用同一个 Muxer，录制的开关都落在它上面。
// Muxer 还没建好（比如鉴权没放行）时返回 nil。
type MuxerProvider interface{ Muxer() *Muxer }

// RegistObserver 在流注册、注销时被通知（先于全局事件）。
type RegistObserver interface {
	OnRegist(src *Source, regist bool)
}

// ReaderObserver 在流的观看人数变化时被通知。
type ReaderObserver interface{ OnReaderChanged(src *Source, size int) }

// BytesSpeed 统计字节数和码率：码率至少隔 1 秒重新算一次（累计超过 1MB 时提前算），和官方 BytesSpeed 一致。
type BytesSpeed struct {
	mu    sync.Mutex
	clock func() time.Time
	last  time.Time
	bytes uint64
	total uint64
	speed uint64
}

// NewBytesSpeed 创建统计器，clock 为 nil 时用系统时钟。
func NewBytesSpeed(clock func() time.Time) *BytesSpeed {
	if clock == nil {
		clock = time.Now
	}
	return &BytesSpeed{clock: clock, last: clock()}
}

// Add 累加字节数。
func (b *BytesSpeed) Add(n uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.bytes += n
	if b.bytes > speedFlushBytes {
		b.compute()
	}
	b.total += n
}

// Speed 返回码率（字节每秒）。离上次计算不到 1 秒时返回上次的结果。
func (b *BytesSpeed) Speed() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.clock().Sub(b.last) < speedMinInterval {
		return b.speed
	}
	return b.compute()
}

// Total 返回累计字节数。
func (b *BytesSpeed) Total() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.total
}

// compute 用上次计算以来的字节数和经过的毫秒数重新算码率，调用方持有锁。经过时间为 0 时保持原值。
func (b *BytesSpeed) compute() uint64 {
	elapsed := b.clock().Sub(b.last).Milliseconds()
	if elapsed <= 0 {
		return b.speed
	}
	b.speed = b.bytes * 1000 / uint64(elapsed)
	b.last = b.clock()
	b.bytes = 0
	return b.speed
}

// Source 是注册表里的一路流：一个协议（schema）下的一条记录。同一路推流在不同协议下各有一条。
type Source struct {
	schema string
	tuple  MediaTuple
	clock  func() time.Time
	born   time.Time

	speed   [2]*BytesSpeed // 下标是 TrackVideo、TrackAudio
	readers atomic.Int64
	// players 是各协议的播放会话登记在这一路输出上的观看者，按登记先后排列。
	playersMu sync.Mutex
	players   []*Player
	owned     atomic.Bool

	mu          sync.RWMutex
	origin      Origin
	pull        *ffmpegBinding
	reg         *Registry
	releaseStat func()
	done        chan struct{} // 直播容器注销时只通知该输出的订阅者，其他协议仍共用帧环。
	attach      any
	dynamic     bool // 直播中途开启的容器按现有轨道顺序封装。
}

// NewSource 创建一路流。关闭虚拟主机或 vhost 为空时，vhost 用默认值，和官方构造函数一致。
// clock 为 nil 时用系统时钟。流创建后还没有注册，用 Registry.Register 注册。
func NewSource(schema string, tuple MediaTuple, enableVhost bool, clock func() time.Time) *Source {
	if clock == nil {
		clock = time.Now
	}
	if !enableVhost || tuple.Vhost == "" {
		tuple.Vhost = DefaultVhost
	}
	s := &Source{schema: schema, tuple: tuple, clock: clock, born: clock()}
	s.speed[TrackVideo] = NewBytesSpeed(clock)
	s.speed[TrackAudio] = NewBytesSpeed(clock)
	return s
}

// Schema 返回协议名（rtmp、rtsp、hls、ts、fmp4、hls.fmp4）。
func (s *Source) Schema() string { return s.schema }

// Tuple 返回流的标识（vhost、app、stream、params）。
func (s *Source) Tuple() MediaTuple { return s.tuple }

// URL 返回 schema://vhost/app/stream 形式的地址。
func (s *Source) URL() string { return s.schema + schemeSep + s.tuple.ShortURL() }

// CreateStamp 返回流创建时的 Unix 时间（秒）。
func (s *Source) CreateStamp() uint64 { return uint64(s.born.Unix()) }

// AliveSecond 返回流存活的秒数。用单调时钟算，系统时间被改动也不会回退。
func (s *Source) AliveSecond() uint64 { return uint64(max(s.clock().Sub(s.born), 0) / time.Second) }

// AddBytes 记录一类轨道收到的字节数，用于码率和总字节数。
func (s *Source) AddBytes(t TrackType, n uint64) {
	if t == TrackVideo || t == TrackAudio {
		s.speed[t].Add(n)
	}
}

// BytesSpeed 返回码率；t 不是视频或音频时返回两者之和，和官方一致。
func (s *Source) BytesSpeed(t TrackType) uint64 {
	if t == TrackVideo || t == TrackAudio {
		return s.speed[t].Speed()
	}
	return s.speed[TrackVideo].Speed() + s.speed[TrackAudio].Speed()
}

// TotalBytes 返回累计字节数；t 不是视频或音频时返回两者之和。
func (s *Source) TotalBytes(t TrackType) uint64 {
	if t == TrackVideo || t == TrackAudio {
		return s.speed[t].Total()
	}
	return s.speed[TrackVideo].Total() + s.speed[TrackAudio].Total()
}

// SetOrigin 设置流的来源（推流会话、拉流代理等）。
func (s *Source) SetOrigin(o Origin) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.origin = o
}

// SetAttachment 挂一份协议私有的数据在流上（比如 HLS 流的 m3u8 内存副本），供各协议自己的 HTTP 处理取用。
func (s *Source) SetAttachment(v any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attach = v
}

// Attachment 返回挂在流上的协议私有数据，没挂过时为 nil。
func (s *Source) Attachment() any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.attach
}

// getOrigin 返回当前来源，没有设置时为 nil。
func (s *Source) getOrigin() Origin {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.origin
}

// ReaderCount 返回本协议当前的观看人数。
func (s *Source) ReaderCount() int { return int(s.readers.Load()) }

// AddReader 观看人数加一，返回加之后的人数，并通知来源「人数变化」。
func (s *Source) AddReader() int { return s.changeReaders(1) }

// RemoveReader 观看人数减一（不会减到负数），返回减之后的人数，并通知来源「人数变化」。
func (s *Source) RemoveReader() int { return s.changeReaders(-1) }

// changeReaders 原子地调整观看人数，再通知来源。人数已经是 0 时不再减。
func (s *Source) changeReaders(delta int64) int {
	for {
		cur := s.readers.Load()
		next := max(cur+delta, 0)
		if s.readers.CompareAndSwap(cur, next) {
			if o, ok := s.getOrigin().(ReaderObserver); ok {
				o.OnReaderChanged(s, int(next))
			}
			return int(next)
		}
	}
}

// TotalReaderCount 返回所有协议加起来的观看人数；来源没有汇总能力时用本协议的人数。
func (s *Source) TotalReaderCount() int {
	if o, ok := s.getOrigin().(TotalReaderCounter); ok {
		return o.TotalReaders()
	}
	return s.ReaderCount()
}

// ffmpegBinding 仅覆盖 FFmpeg 来源信息，轨道、连接、录制和关闭仍由原推流会话提供。
type ffmpegBinding struct {
	url       string
	closeTask func()
}

// BindFFmpeg 为本机回推流登记拉流来源，返回的解除函数只撤销自己的绑定，避免旧任务影响新任务。
func (s *Source) BindFFmpeg(url string, closeTask func()) func() {
	binding := &ffmpegBinding{url: url, closeTask: closeTask}
	s.mu.Lock()
	s.pull = binding
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.pull == binding {
			s.pull = nil
		}
	}
}

// ffmpegPull 取当前绑定快照，调用外部关闭逻辑前必须释放流的锁。
func (s *Source) ffmpegPull() *ffmpegBinding {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.pull
}

// OriginType 优先返回本机回推的拉流来源，没有来源时是 unknown。
func (s *Source) OriginType() OriginType {
	if s.ffmpegPull() != nil {
		return OriginFFmpegPull
	}
	if o := s.getOrigin(); o != nil {
		return o.Type()
	}
	return OriginUnknown
}

// OriginURL 返回来源地址；没有来源或来源返回空串时，用流自己的地址。
func (s *Source) OriginURL() string {
	if p := s.ffmpegPull(); p != nil {
		return p.url
	}
	if o := s.getOrigin(); o != nil {
		if u := o.URL(); u != "" {
			return u
		}
	}
	return s.URL()
}

// OriginSock 返回来源的连接信息，没有时为 nil。
func (s *Source) OriginSock() *SockInfo {
	if o := s.getOrigin(); o != nil {
		return o.Sock()
	}
	return nil
}

// Seek 拖动进度，来源不支持时返回 false。
func (s *Source) Seek(stamp uint32) bool {
	o, ok := s.getOrigin().(Seeker)
	return ok && o.Seek(stamp)
}

// Pause 暂停或恢复，来源不支持时返回 false。
func (s *Source) Pause(pause bool) bool {
	o, ok := s.getOrigin().(Pauser)
	return ok && o.Pause(pause)
}

// SetSpeed 设置倍速，来源不支持时返回 false。
func (s *Source) SetSpeed(speed float32) bool {
	o, ok := s.getOrigin().(SpeedSetter)
	return ok && o.SetSpeed(speed)
}

// Close 关闭这路流。有人观看且不是强制关闭时不关，返回 false；没有来源时也返回 false。
func (s *Source) Close(force bool) bool {
	o := s.getOrigin()
	if o == nil {
		return false
	}
	if !force && s.TotalReaderCount() > 0 {
		return false
	}
	p := s.ffmpegPull()
	if !o.Close() {
		return false
	}
	if p != nil {
		s.mu.Lock()
		if s.pull == p {
			s.pull = nil
		}
		s.mu.Unlock()
		p.closeTask()
	}
	return true
}

// SnapshotOnChange 返回注册通知的内容能否在事件发生的当下就生成。
// 来源读轨道、丢包率时不会去拿事件调用者可能正持有的锁才能返回 true（比如 WebRTC 推流读的是无锁快照）；
// 其余来源（拉流代理等）的状态读取要拿自己的锁，在事件里同步读会死锁，所以返回 false，由调用方稍后再生成。
func (s *Source) SnapshotOnChange() bool {
	o, ok := s.getOrigin().(interface{ SnapshotOnChange() bool })
	return ok && o.SnapshotOnChange()
}

// LossRate 返回某类轨道的丢包率，来源没有统计时是 -1。
func (s *Source) LossRate(t TrackType) float32 {
	if o, ok := s.getOrigin().(LossRater); ok {
		return o.LossRate(t)
	}
	return unknownLossRate
}

// Tracks 返回流的轨道，ready 为真时只要已就绪的；没有来源、来源不提供轨道或来源出错 panic 时返回空。
func (s *Source) Tracks(ready bool) (tracks []Track) {
	o, ok := s.getOrigin().(TrackProvider)
	if !ok {
		return nil
	}
	// 来源的实现出错 panic 时按没有轨道处理，和官方「监听者抛异常返回空」一致。
	defer func() {
		if recover() != nil {
			tracks = nil
		}
	}()
	return o.Tracks(ready)
}

// IsRecording 返回某种录制是否在进行。
func (s *Source) IsRecording(kind RecordKind) bool {
	o, ok := s.getOrigin().(RecordState)
	return ok && o.IsRecording(kind)
}

// SetupRecord 让直播容器使用当前源的注册表，文件类录制通过复用器的工厂创建。
func (s *Source) SetupRecord(k OutputKind, start bool, customPath string, maxSecond uint64) bool {
	if m := s.muxer(); m != nil {
		if k == OutputFMP4 || k == OutputTS {
			return m.setupContainer(s.registry(), k, start)
		}
		return m.SetupRecord(k, start, customPath, maxSecond)
	}
	return false
}

// IsOutputRecording 查询五种输出。直播容器由客户端按需封装，实际登记决定能否访问。
func (s *Source) IsOutputRecording(k OutputKind) bool {
	m := s.muxer()
	if m != nil && (k == OutputFMP4 || k == OutputTS) {
		return m.container(s.registry(), k) != nil
	}
	return m != nil && m.IsRecording(k)
}

// muxer 取流背后的 Muxer，来源不提供时返回 nil。
func (s *Source) muxer() *Muxer {
	if p, ok := s.getOrigin().(MuxerProvider); ok {
		return p.Muxer()
	}
	return nil
}

// Ownership 抢占流的所有权：第一个调用者拿到释放函数，在释放之前其他调用者拿到 nil。
// 用于保证同一路流同一时刻只有一个推流者。释放函数可重复调用，只有第一次生效。
func (s *Source) Ownership() (release func()) {
	if !s.owned.CompareAndSwap(false, true) {
		return nil
	}
	var once sync.Once
	return func() { once.Do(func() { s.owned.Store(false) }) }
}

// Unregister 把自己从注册表里注销，并发出注销事件。没有注册过或已经注销时返回 false。
func (s *Source) Unregister() bool {
	reg := s.registry()
	return reg != nil && reg.Unregister(s)
}

// registry 取出当前登记表后释放源锁，避免登记与查询的锁顺序相反。
func (s *Source) registry() *Registry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.reg
}

// ContainerInfo 返回直播容器的创建方式和本次登记的结束通知，供读者选择轨道顺序并在注销时退出。
func (s *Source) ContainerInfo() (dynamic bool, done <-chan struct{}) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dynamic, s.done
}

// setRegistry 同步流的登记和播放生命周期，重新登记时为新读者分配独立通知。
func (s *Source) setRegistry(r *Registry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.releaseStat != nil {
		s.releaseStat()
		s.releaseStat = nil
	}
	if r != nil {
		s.releaseStat = r.Stats.Track(stat.MediaSource)
	}
	s.reg = r
	if r != nil && (s.schema == SchemaTS || s.schema == SchemaFMP4) {
		s.done = make(chan struct{})
	}
	if r == nil {
		if s.done != nil {
			close(s.done)
		}
		s.pull = nil
	}
}
