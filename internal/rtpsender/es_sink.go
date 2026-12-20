package rtpsender

import (
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// esSink 按编码选择 H264/H265/AAC/G711 打包器或通用分片；对应官方 RtpCacheRaw。
type esSink struct {
	args    Args
	onPkts  func([]*rtp.Packet)
	video   rtpVideo
	audio   rtpAudio
	onlyAud bool
	index   int // ES 只有一个打包器，固定使用首条匹配的轨道。
	ssrc    uint32
}

type rtpVideo interface {
	Input(f media.Frame) []*rtp.Packet
	Flush() []*rtp.Packet
}

type rtpAudio interface {
	Input(f media.Frame) []*rtp.Packet
}

// newESSink 创建 ES 外发管线。
func newESSink(args Args, onPkts func([]*rtp.Packet)) (*esSink, error) {
	ssrc, err := parseSSRC(args.SSRC)
	if err != nil {
		return nil, err
	}
	s := &esSink{ssrc: ssrc, args: args, onPkts: onPkts, onlyAud: args.OnlyAudio}
	return s, nil
}

// AddTrack 为轨道创建对应的 RTP 打包器。
// 允许超长：集中按 H264、H265、AAC、G711 等编码类型初始化打包器。
func (s *esSink) AddTrack(t media.Track) bool {
	c := t.Codec()
	if (c.TrackType() == media.TrackAudio) != s.onlyAud || s.video != nil || s.audio != nil {
		return false
	}
	switch c {
	case media.CodecH264:
		m, err := rtp.NewMaker(rtp.MakerConfig{
			PayloadType: s.args.PayloadType,
			SSRC:        s.ssrc,
			MTU:         s.args.VideoMTU,
			SampleRate:  90000,
		})
		if err != nil {
			return false
		}
		s.video = rtp.NewH264Encoder(m, rtp.VideoOptions{StapA: s.args.H264StapA, LowLatency: s.args.LowLatency})
	case media.CodecH265:
		m, err := rtp.NewMaker(rtp.MakerConfig{
			PayloadType: s.args.PayloadType,
			SSRC:        s.ssrc,
			MTU:         s.args.VideoMTU,
			SampleRate:  90000,
		})
		if err != nil {
			return false
		}
		s.video = rtp.NewH265Encoder(m, rtp.VideoOptions{LowLatency: s.args.LowLatency})
	case media.CodecOpus:
		m, err := rtp.NewMaker(rtp.MakerConfig{
			PayloadType: s.args.PayloadType, SSRC: s.ssrc,
			MTU: s.args.AudioMTU, SampleRate: uint32(t.Info().SampleRate),
		})
		if err != nil {
			return false
		}
		s.audio = rtp.NewOpusEncoder(m)
	case media.CodecAAC:
		rate := t.Info().SampleRate
		if rate == 0 {
			rate = 44100
		}
		m, err := rtp.NewMaker(rtp.MakerConfig{
			PayloadType: s.args.PayloadType,
			SSRC:        s.ssrc,
			MTU:         s.args.AudioMTU,
			SampleRate:  uint32(rate),
		})
		if err != nil {
			return false
		}
		s.audio = rtp.NewAACEncoder(m)
	case media.CodecG711A, media.CodecG711U:
		rate := t.Info().SampleRate
		if rate == 0 {
			rate = 8000
		}
		m, err := rtp.NewMaker(rtp.MakerConfig{
			PayloadType: s.args.PayloadType,
			SSRC:        s.ssrc,
			MTU:         s.args.AudioMTU,
			SampleRate:  uint32(rate),
		})
		if err != nil {
			return false
		}
		encoder := rtp.NewG711Encoder(m, int(rate), 1, 16)
		encoder.SetPacketDuration(s.args.G711Duration)
		s.audio = encoder
	default:
		enc, err := newFragmentEncoder(s.args.SSRC, s.args.PayloadType, s.args.VideoMTU, 90000)
		if err != nil {
			return false
		}
		s.video = &genericVideo{enc: enc}
	}
	s.index = media.TrackIndex(t)
	return true
}

// AddTrackCompleted 响应轨道添加完成事件。
func (s *esSink) AddTrackCompleted() {}

// InputFrame 将单帧音视频数据送入对应的编码器打包成 RTP 包。
func (s *esSink) InputFrame(f media.Frame) bool {
	if f.TrackIndex() != s.index || s.onlyAud && f.Codec.TrackType() == media.TrackVideo {
		return false
	}
	var pkts []*rtp.Packet
	switch f.Codec.TrackType() {
	case media.TrackVideo:
		if s.video == nil {
			return false
		}
		pkts = s.video.Input(f)
	case media.TrackAudio:
		if s.audio == nil {
			return false
		}
		pkts = s.audio.Input(f)
	default:
		return false
	}
	if len(pkts) > 0 {
		s.onPkts(pkts)
	}
	return true
}

// Flush 刷新视频编码器的残留数据包。
func (s *esSink) Flush() {
	if s.video != nil {
		if pkts := s.video.Flush(); len(pkts) > 0 {
			s.onPkts(pkts)
		}
	}
}

// genericVideo 用通用分片器打不支持专用打包器的视频编码。
type genericVideo struct {
	enc *fragmentEncoder
}

// Input 将通用视频帧分片编码为 RTP 包。
func (g *genericVideo) Input(f media.Frame) []*rtp.Packet {
	payload := f.Payload()
	if f.Prefix > 0 && len(f.Data) > f.Prefix {
		payload = f.Data[f.Prefix:]
	}
	return g.enc.encode(media.TrackVideo, payload, f.IsKey(), f.DTS)
}

// Flush 实现编码器刷新接口。
func (g *genericVideo) Flush() []*rtp.Packet { return nil }
