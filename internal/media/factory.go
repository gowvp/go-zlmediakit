package media

import (
	"errors"
	"sync"
	"time"
)

// TrackParams 是创建空轨道时的参数，对应官方 getTrackByCodecId 的三个参数。
// H.264、H.265、AAC、Opus 忽略它们（参数从码流里学），G.711 也忽略（固定 8000Hz 单声道）。
type TrackParams struct {
	SampleRate int
	Channels   int
	SampleBit  int
}

// TrackFactory 按编码创建一条空轨道。
type TrackFactory func(p TrackParams, now func() time.Time) (Track, error)

// Factory 是编码到轨道工厂的注册表，对应官方 Factory 的 getTrackByCodecId。
// 后续协议卡实现的新编码用 Register 登记即可；没有登记的编码属于「只转发、不解析」的编码。
type Factory struct {
	mu        sync.RWMutex
	factories map[CodecID]TrackFactory
}

// ErrUnsupportedCodec 表示这个编码没有登记轨道工厂。
var ErrUnsupportedCodec = errors.New("media: 编码没有登记轨道工厂")

// NewFactory 创建注册表，并登记本包实现的编码：H264、H265、AV1、VP8、VP9、AAC、G711A、G711U、Opus、MP3、JPEG、MP2 音视频和 L16。
func NewFactory() *Factory {
	f := &Factory{factories: map[CodecID]TrackFactory{}}
	f.Register(CodecH264, func(_ TrackParams, now func() time.Time) (Track, error) {
		return NewH264Track(nil, nil, now), nil
	})
	f.Register(CodecH265, func(_ TrackParams, now func() time.Time) (Track, error) {
		return NewH265Track(nil, nil, nil, now), nil
	})
	f.Register(CodecAAC, func(_ TrackParams, now func() time.Time) (Track, error) {
		return NewAACTrack(nil, now)
	})
	for _, c := range []CodecID{CodecG711A, CodecG711U} {
		f.Register(c, func(_ TrackParams, now func() time.Time) (Track, error) {
			return NewG711Track(c, now)
		})
	}
	f.Register(CodecOpus, func(_ TrackParams, now func() time.Time) (Track, error) {
		return NewOpusTrack(now), nil
	})
	f.Register(CodecAV1, func(_ TrackParams, now func() time.Time) (Track, error) { return NewAV1Track(0, now), nil })
	for _, id := range []CodecID{CodecVP8, CodecVP9} {
		f.Register(id, func(_ TrackParams, now func() time.Time) (Track, error) { return NewVPxTrack(id, 0, now), nil })
	}
	f.Register(CodecMP3, func(p TrackParams, now func() time.Time) (Track, error) {
		return NewMP3Track(p.SampleRate, p.Channels, now), nil
	})
	f.Register(CodecMP2V, func(_ TrackParams, now func() time.Time) (Track, error) { return NewMP2VTrack(now), nil })
	f.Register(CodecJPEG, func(_ TrackParams, now func() time.Time) (Track, error) {
		return &jpegTrack{videoTrack: videoTrack{trackBase: newTrackBase(CodecJPEG, now)}}, nil
	})
	for _, id := range []CodecID{CodecL16, CodecMP2A} {
		f.Register(id, func(p TrackParams, now func() time.Time) (Track, error) {
			return &rtpAudioTrack{audioTrack: audioTrack{trackBase: newTrackBase(id, now), sampleRate: p.SampleRate, channels: p.Channels, sampleBit: audioSampleBit}}, nil
		})
	}
	return f
}

// Register 登记（或替换）一个编码的轨道工厂。
func (f *Factory) Register(codec CodecID, fn TrackFactory) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.factories[codec] = fn
}

// Registered 返回这个编码有没有登记轨道工厂。
func (f *Factory) Registered(codec CodecID) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	_, ok := f.factories[codec]
	return ok
}

// NewTrack 按编码创建空轨道，没有登记的编码返回 ErrUnsupportedCodec。
func (f *Factory) NewTrack(codec CodecID, p TrackParams, now func() time.Time) (Track, error) {
	f.mu.RLock()
	fn, ok := f.factories[codec]
	f.mu.RUnlock()
	if !ok {
		return nil, ErrUnsupportedCodec
	}
	return fn(p, now)
}
