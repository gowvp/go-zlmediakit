package media

import (
	"errors"
	"slices"
	"sync"
	"time"
)

// adtsHeaderLen 是 ADTS 头的字节数。
const adtsHeaderLen = 7

// ErrBadAudioCodec 表示 InputAudio 在没有 InitAudio 时被调用，或者音频编码不是音频。
var ErrBadAudioCodec = errors.New("media: 还没有初始化音频轨道")

// PublisherVideo 是 InitVideo 的参数。宽高、帧率、码率只用于描述，轨道的真实参数仍从码流里解析（和官方一致）。
type PublisherVideo struct {
	Codec   CodecID
	Width   int
	Height  int
	FPS     float32
	BitRate int
}

// PublisherAudio 是 InitAudio 的参数，采样率、声道数、位宽用来创建 G.711、Opus 等不从码流里解析的轨道。
type PublisherAudio struct {
	Codec      CodecID
	SampleRate int
	Channels   int
	SampleBit  int
}

// Publisher 是给协议层和测试用的「喂帧入口」：先声明视频、音频轨道，再不断输入原始帧，
// 帧经过轨道的就绪等待后从 Sink 的出口发出。时间戳为 0 的帧按 Publisher 创建后经过的时间补上。
// 同一个 Publisher 可以被多个 goroutine 同时使用（内部串行）。
type Publisher struct {
	mu      sync.Mutex
	sink    *Sink
	factory *Factory
	clock   func() time.Time
	start   time.Time
	audio   *PublisherAudio
}

// NewPublisher 创建喂帧入口。factory 为 nil 时用默认的轨道注册表；clock 为 nil 时用系统时钟。
func NewPublisher(sink *Sink, factory *Factory, clock func() time.Time) *Publisher {
	if factory == nil {
		factory = NewFactory()
	}
	if clock == nil {
		clock = time.Now
	}
	return &Publisher{sink: sink, factory: factory, clock: clock, start: clock()}
}

// elapsedMS 返回创建以来经过的毫秒数，用作没有时间戳的帧的时间戳。
func (p *Publisher) elapsedMS() uint64 { return uint64(max(p.clock().Sub(p.start).Milliseconds(), 0)) }

// InitVideo 声明一路视频轨道，返回轨道是否被接受（已有视频、已全部就绪等情况会被拒绝）。
func (p *Publisher) InitVideo(info PublisherVideo) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, err := p.factory.NewTrack(info.Codec, TrackParams{}, p.clock)
	if err != nil {
		return false, err
	}
	return p.sink.AddTrack(t), nil
}

// InitAudio 声明一路音频轨道，返回轨道是否被接受。
func (p *Publisher) InitAudio(info PublisherAudio) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, err := p.factory.NewTrack(info.Codec, TrackParams{SampleRate: info.SampleRate, Channels: info.Channels, SampleBit: info.SampleBit}, p.clock)
	if err != nil {
		return false, err
	}
	ok := p.sink.AddTrack(t)
	if ok {
		p.audio = &info
	}
	return ok, nil
}

// AddTrackCompleted 声明轨道已经加完。
func (p *Publisher) AddTrackCompleted() error { return p.sink.AddTrackCompleted() }

// InputH264 输入一帧 H.264（带起始码的 NAL）。dts 为 0 时用经过的时间，pts 为 0 时等于 dts。
func (p *Publisher) InputH264(data []byte, dts, pts uint64) (bool, error) {
	return p.inputVideo(CodecH264, data, dts, pts)
}

// InputH265 输入一帧 H.265（带起始码的 NAL），时间戳规则同 InputH264。
func (p *Publisher) InputH265(data []byte, dts, pts uint64) (bool, error) {
	return p.inputVideo(CodecH265, data, dts, pts)
}

// inputVideo 补全时间戳、识别起始码长度后交给 Sink。
func (p *Publisher) inputVideo(codec CodecID, data []byte, dts, pts uint64) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if dts == 0 {
		dts = p.elapsedMS()
	}
	if pts == 0 {
		pts = dts
	}
	return p.sink.InputFrame(Frame{Codec: codec, DTS: dts, PTS: pts, Data: slices.Clone(data), Prefix: annexBPrefix(data)})
}

// annexBPrefix 返回数据开头的起始码长度：00 00 00 01 是 4，00 00 01 是 3，都不是是 0。
func annexBPrefix(data []byte) int {
	switch {
	case len(data) >= 4 && data[0] == 0 && data[1] == 0 && data[2] == 0 && data[3] == 1:
		return 4
	case len(data) >= 3 && data[0] == 0 && data[1] == 0 && data[2] == 1:
		return 3
	}
	return 0
}

// InputAAC 输入一帧 AAC。adts 为 nil 表示 data 是不带 ADTS 头的裸帧（轨道按配置补头）；
// 否则 adts 必须是 7 字节的 ADTS 头，和 data 拼成一帧。dts 为 0 时用经过的时间。
func (p *Publisher) InputAAC(data []byte, dts uint64, adts []byte) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if dts == 0 {
		dts = p.elapsedMS()
	}
	f := Frame{Codec: CodecAAC, DTS: dts}
	if adts == nil {
		f.Data = slices.Clone(data)
	} else {
		f.Data = slices.Concat(adts[:min(len(adts), adtsHeaderLen)], data)
		f.Prefix = adtsHeaderLen
	}
	return p.sink.InputFrame(f)
}

// InputAudio 输入一帧 InitAudio 声明的编码的音频（G.711、Opus 等，没有前缀）。dts 为 0 时用经过的时间，pts 等于 dts。
func (p *Publisher) InputAudio(data []byte, dts uint64) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.audio == nil {
		return false, ErrBadAudioCodec
	}
	if dts == 0 {
		dts = p.elapsedMS()
	}
	return p.sink.InputFrame(Frame{Codec: p.audio.Codec, DTS: dts, PTS: dts, Data: slices.Clone(data)})
}
