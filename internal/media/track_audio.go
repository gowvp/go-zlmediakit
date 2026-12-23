package media

import (
	"errors"
	"slices"
	"time"
)

// 音频轨的固定参数，数值和官方 G711.h、Opus.h、AAC.h 一致。
const (
	// g711SampleRate、g711Channels 是 G.711 轨道的固定参数：官方不管 SDP 或推流里写的是什么，一律 8000Hz 单声道。
	g711SampleRate = 8000
	g711Channels   = 1
	// opusSampleRate、opusChannels 是 Opus 轨道的固定参数。
	opusSampleRate = 48000
	opusChannels   = 2
	// audioSampleBit 是所有音频轨统一报告的位深。
	audioSampleBit = 16
	// aacSamplesPerFrame 是一帧 AAC 的采样数，用来推算同一包里后续 ADTS 帧的时间戳。
	aacSamplesPerFrame = 1024
	// aacMinConfigLen 是 AAC 配置的最小字节数。
	aacMinConfigLen = 2
)

// AAC 轨道的错误。
var (
	// ErrAACConfigTooShort 表示创建 AAC 轨道时配置不足 2 字节（官方抛 invalid_argument）。
	ErrAACConfigTooShort = errors.New("aac: adts配置必须最少2个字节")
	// ErrAACNotReady 表示没有配置的 AAC 轨道收到了不带 ADTS 头的帧（官方 CHECK(ready()) 失败）。
	ErrAACNotReady = errors.New("aac: 轨道没有就绪，无法给裸帧加 ADTS 头")
	// ErrAACZeroSampleRate 表示 ADTS 包里有多帧但采样率是 0（官方会除零崩溃）。
	ErrAACZeroSampleRate = errors.New("aac: 采样率为 0，无法推算后续帧的时间戳")
)

// audioTrack 是音频轨共用的部分：采样率、声道、位深和统计。
type audioTrack struct {
	trackBase
	sampleRate, channels, sampleBit int
}

// info 返回音频轨的 getMediaList 字段。
func (a *audioTrack) info(ready bool) TrackInfo {
	ti := a.baseInfo(ready)
	ti.SampleRate = a.sampleRate
	ti.Channels = a.channels
	ti.SampleBit = a.sampleBit
	return ti
}

// AACTrack 是 AAC 音频轨，参数来自 AudioSpecificConfig。
type AACTrack struct {
	audioTrack
	cfg []byte
}

// NewAACTrack 创建 AAC 轨道。cfg 是 AudioSpecificConfig，可以为空（以后从带 ADTS 头的帧里学到），
// 不为空时至少 2 字节。官方在配置触发 assert 时会抛异常，这里返回 ErrAACAssert。
func NewAACTrack(cfg []byte, now func() time.Time) (*AACTrack, error) {
	t := &AACTrack{audioTrack: audioTrack{trackBase: newTrackBase(CodecAAC, now), sampleBit: audioSampleBit}}
	if cfg == nil {
		return t, nil
	}
	if len(cfg) < aacMinConfigLen {
		return nil, ErrAACConfigTooShort
	}
	t.cfg = slices.Clone(cfg)
	if err := t.update(); err != nil {
		return nil, err
	}
	return t, nil
}

// Ready 在有配置时为真（不要求配置能解析出采样率，和官方一致）。
func (t *AACTrack) Ready() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ready()
}

// ready 是 Ready 的不加锁版本，调用方必须已经持有 t.mu。
func (t *AACTrack) ready() bool {
	return len(t.cfg) > 0
}

// Config 返回当前的 AudioSpecificConfig。
func (t *AACTrack) Config() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cfg
}

// Info 返回轨道信息。
func (t *AACTrack) Info() TrackInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info(t.ready())
}

// update 用当前配置重新解析采样率、声道；配置无效时保留旧值，断言失败返回错误。
func (t *AACTrack) update() error {
	info, err := ParseAACConfig(t.cfg)
	if errors.Is(err, ErrAACAssert) {
		return err
	}
	if err == nil {
		t.sampleRate, t.channels = info.SampleRate, info.Channels
	}
	return nil
}

// Input 输入一帧。不带 ADTS 头的裸帧先按配置补上头；带头的帧按头里的长度拆成单帧，
// 每帧时间戳按 1024 个采样递增，规则和官方 AACTrack::inputFrame 一致。
func (t *AACTrack) Input(f Frame) ([]Frame, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f.Codec = CodecAAC
	if f.Prefix == 0 {
		return t.inputRaw(f)
	}
	return t.inputADTS(f)
}

// inputRaw 给裸帧补 ADTS 头后处理。轨道没有配置或配置不能生成头时返回错误（官方 CHECK 失败）。
func (t *AACTrack) inputRaw(f Frame) ([]Frame, error) {
	if !t.ready() {
		return nil, ErrAACNotReady
	}
	hdr, err := DumpAACConfig(t.cfg, len(f.Data))
	if err != nil {
		return nil, err
	}
	data := slices.Concat(hdr, f.Data)
	return t.inputOne(Frame{Codec: CodecAAC, DTS: f.DTS, Data: data, Prefix: len(hdr)})
}

// inputADTS 处理带 ADTS 头的帧：整帧刚好是一个 ADTS 帧就直接处理，否则逐帧拆开。
func (t *AACTrack) inputADTS(f Frame) ([]Frame, error) {
	var out []Frame
	dts, pts := f.DTS, f.PTS
	for ptr := 0; ptr < len(f.Data); {
		frameLen := AACFrameLength(f.Data[ptr:])
		if frameLen < ADTSHeaderLen {
			break
		}
		if frameLen == len(f.Data) {
			return t.inputOne(f)
		}
		if ptr+frameLen > len(f.Data) {
			break
		}
		sub := Frame{Codec: CodecAAC, DTS: dts, PTS: pts, Data: f.Data[ptr : ptr+frameLen], Prefix: ADTSHeaderLen}
		ptr += frameLen
		got, err := t.inputOne(sub)
		if err != nil {
			return out, err
		}
		out = append(out, got...)
		if t.sampleRate == 0 {
			return out, ErrAACZeroSampleRate
		}
		step := uint64(aacSamplesPerFrame * 1000 / t.sampleRate)
		dts += step
		pts += step
	}
	return out, nil
}

// inputOne 处理一个完整的 ADTS 帧：还没有配置时用它的头生成配置；有负载才转发。
func (t *AACTrack) inputOne(f Frame) ([]Frame, error) {
	if len(t.cfg) == 0 && f.Prefix > 0 {
		cfg, err := MakeAACConfig(f.Data[:f.Prefix])
		if errors.Is(err, ErrAACAssert) {
			return nil, err
		}
		t.cfg = cfg
		if err := t.update(); err != nil {
			return nil, err
		}
	}
	if len(f.Data) > f.Prefix {
		return []Frame{t.forward(f)}, nil
	}
	return nil, nil
}

// G711Track 是 G.711（A 律或 μ 律）音频轨，参数固定为 8000Hz、单声道、16 位。
type G711Track struct {
	audioTrack
}

// NewG711Track 创建 G.711 轨道，codec 只能是 CodecG711A 或 CodecG711U。
func NewG711Track(codec CodecID, now func() time.Time) (*G711Track, error) {
	if codec != CodecG711A && codec != CodecG711U {
		return nil, errors.New("g711: 编码必须是 PCMA 或 PCMU")
	}
	return &G711Track{audioTrack{
		trackBase:  newTrackBase(codec, now),
		sampleRate: g711SampleRate, channels: g711Channels, sampleBit: audioSampleBit,
	}}, nil
}

// Ready 恒为真：音频参数是固定的。
func (t *G711Track) Ready() bool { return true }

// Info 返回轨道信息。
func (t *G711Track) Info() TrackInfo { return t.info(true) }

// Input 直接转发并计入统计。
func (t *G711Track) Input(f Frame) ([]Frame, error) {
	f.Codec = t.codec
	return []Frame{t.forward(f)}, nil
}

// OpusTrack 是 Opus 音频轨，参数固定为 48000Hz、双声道、16 位。
type OpusTrack struct {
	audioTrack
	extra []byte // RTMP Opus 序列头（OpusHead）
}

// NewOpusTrack 创建 Opus 轨道。
func NewOpusTrack(now func() time.Time) *OpusTrack {
	return &OpusTrack{
		audioTrack: audioTrack{
			trackBase:  newTrackBase(CodecOpus, now),
			sampleRate: opusSampleRate, channels: opusChannels, sampleBit: audioSampleBit,
		},
	}
}

// Ready 恒为真：音频参数是固定的。
func (t *OpusTrack) Ready() bool { return true }

// Info 返回轨道信息。
func (t *OpusTrack) Info() TrackInfo { return t.info(true) }

// Input 直接转发并计入统计。
func (t *OpusTrack) Input(f Frame) ([]Frame, error) {
	f.Codec = t.codec
	return []Frame{t.forward(f)}, nil
}
