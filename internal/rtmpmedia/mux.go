package rtmpmedia

import (
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// Muxer 把帧复用成 RTMP 包，通过 out 回调输出；对应官方 RtmpMuxer 在本卡编码范围内。
type Muxer struct {
	cfg       Config
	out       func(*rtmp.Packet)
	meta      map[string]any
	vEnc      rtmpVideoEncoder
	aEnc      rtmpAudioEncoder
	trackDone bool
}

type rtmpVideoEncoder interface {
	Track() media.Track
	MakeConfig()
	RemakeConfig()
	Input(f media.Frame) error
	Flush()
}

type rtmpAudioEncoder interface {
	Track() media.Track
	MakeConfig()
	RemakeConfig()
	Input(f media.Frame) error
}

// NewMuxer 创建复用器；title 元数据字段由后续 OnTrack 累积。
func NewMuxer(cfg Config, out func(*rtmp.Packet)) *Muxer {
	return &Muxer{cfg: cfg, out: out, meta: map[string]any{"duration": 0.0}}
}

// Metadata 返回当前累积的 onMetaData 对象（AMF 值）。
func (m *Muxer) Metadata() any {
	out := rtmp.Object{}
	for k, v := range m.meta {
		out[k] = v
	}
	titled, err := withTitle(out)
	if err != nil {
		return out
	}
	return titled
}

// OnTrack 登记一路轨道并更新元数据。
func (m *Muxer) OnTrack(t media.Track) {
	switch t.Codec().TrackType() {
	case media.TrackVideo:
		if m.vEnc != nil {
			return
		}
		switch tr := t.(type) {
		case vpxTrack:
			m.vEnc = &vpxEncoder{track: tr, enhanced: m.cfg.Enhanced, out: m.out}
		case *media.H264Track:
			// H.264 RTMP 负载始终用传统 FLV 头；enhanced 仅影响 onMetaData 里的 avc1 FourCC（与官方 H264Rtmp 一致）。
			m.vEnc = newH264Encoder(tr, false, m.out)
		case *media.H265Track:
			m.vEnc = newH265Encoder(tr, m.cfg.Enhanced, m.out)
		}
	case media.TrackAudio:
		if m.aEnc != nil {
			return
		}
		switch tr := t.(type) {
		case *media.AACTrack:
			m.aEnc = newAACEncoder(tr, m.out)
		case *media.G711Track, *media.MP3Track:
			m.aEnc = newRawAudioEncoder(tr, m.out)
		case *media.OpusTrack:
			m.aEnc = newOpusEncoder(tr, m.cfg.Enhanced, m.out)
		}
	}
	addTrackToMeta(m.meta, t, m.cfg.Enhanced)
}

// OnFrame 只发送已创建编码器的轨道，RTMP 不能把同类型的第二条轨道混入首轨。
func (m *Muxer) OnFrame(f media.Frame) error {
	switch f.Codec.TrackType() {
	case media.TrackVideo:
		if m.vEnc != nil && media.TrackIndex(m.vEnc.Track()) == f.TrackIndex() {
			return m.vEnc.Input(f)
		}
	case media.TrackAudio:
		if m.aEnc != nil && media.TrackIndex(m.aEnc.Track()) == f.TrackIndex() {
			return m.aEnc.Input(f)
		}
	}
	return nil
}

// OnTracksDone 轨道齐全后按需补上静音 AAC，再生成配置包。
func (m *Muxer) OnTracksDone() {
	m.trackDone = true
	if !m.cfg.DirectProxy {
		m.addMuteAudioTrackIfNeeded()
	}
	if m.vEnc != nil {
		m.vEnc.MakeConfig()
	}
	if m.aEnc != nil {
		m.aEnc.MakeConfig()
	}
}

// muteAACExtra 是官方 MediaSink::addMuteAudioTrack 用的 AudioSpecificConfig（0x1588）。
var muteAACExtra = []byte{0x15, 0x88}

// EnsureMuteTrack 在转协议播放前确保已补静音 AAC 轨（供 MetaData/ConfigFrames 与金样一致）。
func (m *Muxer) EnsureMuteTrack() {
	m.addMuteAudioTrackIfNeeded()
}

// addMuteAudioTrackIfNeeded 在转协议且没有音频轨时补一条静音 AAC，元数据字段与桥接金样一致。
func (m *Muxer) addMuteAudioTrackIfNeeded() {
	if m.aEnc != nil {
		return
	}
	tr, err := media.NewAACTrack(muteAACExtra, nil)
	if err != nil {
		return
	}
	m.aEnc = newAACEncoder(tr, m.out)
	addTrackToMeta(m.meta, tr, m.cfg.Enhanced)
	m.meta["audiosamplerate"] = 8000.0
	m.meta["audiosamplesize"] = 16.0
	m.meta["stereo"] = false
	m.meta["audiocodecid"] = float64(rtmpCodecAAC)
	if m.trackDone {
		m.aEnc.MakeConfig()
	}
}

// Flush 刷出视频合并缓存。
func (m *Muxer) Flush() {
	if m.vEnc != nil {
		m.vEnc.Flush()
	}
}

// RemakeConfig 在解复用收到配置帧后按包类型重发序列头，因 OnTracksDone 时轨道可能尚无 extra。
// 轨道还没齐全时不发：官方只在全部轨道就绪时统一生成一次序列头，提前发会让配置被重复统计。
func (m *Muxer) RemakeConfig(typ uint8) {
	if !m.trackDone {
		return
	}
	if typ == rtmp.TypeVideo && m.vEnc != nil {
		m.vEnc.RemakeConfig()
	}
	if typ == rtmp.TypeAudio && m.aEnc != nil {
		m.aEnc.RemakeConfig()
	}
}
