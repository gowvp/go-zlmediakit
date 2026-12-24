package rtpserver

import (
	"log/slog"
	"sync/atomic"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// rtspOutput 只在收流侧按轨道打包计数。播放仍由各会话处理自己的序号、时间戳和重放。
type rtspOutput struct {
	cfg     *config.Snapshot
	reg     *media.Registry
	src     *media.Source
	mux     *media.Muxer
	demand  bool
	started atomic.Bool
	encode  map[int]func(media.Frame) []*rtp.Packet
}

// rtspOutput 每次推流单独建立计数器，禁止复用上次同名流的数据。
func (env *Env) rtspOutput(tuple media.MediaTuple, opt media.ProtocolOption) media.Output {
	cfg := env.Config.Snapshot()
	return &rtspOutput{
		cfg: cfg, reg: env.Registry, demand: opt.RTSPDemand,
		src:    media.NewSource(media.SchemaRTSP, tuple, cfg.Bool("general.enableVhost"), env.Clock),
		encode: make(map[int]func(media.Frame) []*rtp.Packet),
	}
}

// AttachMuxer 留下复用器，在轨道齐备后再读取已设置的推流来源。
func (o *rtspOutput) AttachMuxer(m *media.Muxer) { o.mux = m }

// AddTrack 使用播放端相同的分片规则，每条基本流独立保存参数集和未发完的帧。
func (o *rtspOutput) AddTrack(t media.Track) bool {
	info := t.Info()
	mtu, rate := o.cfg.Int("rtp.videoMtuSize"), uint32(psSampleRate)
	if info.CodecType == media.TrackAudio {
		mtu, rate = o.cfg.Int("rtp.audioMtuSize"), uint32(info.SampleRate)
	}
	maker, err := rtp.NewPacketSizeMaker(rtp.MakerConfig{MTU: mtu, SampleRate: rate})
	if err != nil {
		slog.Warn("国标流 RTSP 打包失败", "stream", o.src.Tuple().Stream, "err", err)
		return false
	}
	opt := rtp.VideoOptions{StapA: o.cfg.Bool("rtp.h264_stap_a"), LowLatency: o.cfg.Bool("rtp.lowLatency")}
	index := media.TrackIndex(t)
	switch t.Codec() {
	case media.CodecH264:
		o.encode[index] = rtp.NewH264Encoder(maker, opt).Input
	case media.CodecH265:
		o.encode[index] = rtp.NewH265Encoder(maker, opt).Input
	case media.CodecAAC:
		o.encode[index] = rtp.NewAACEncoder(maker).Input
	case media.CodecG711A, media.CodecG711U:
		o.encode[index] = rtp.NewG711Encoder(maker, info.SampleRate, info.Channels, info.SampleBit).Input
	case media.CodecOpus:
		o.encode[index] = rtp.NewOpusEncoder(maker).Input
	default:
		return false
	}
	return true
}

// AddTrackCompleted 绑定真正的收流端，等第一包生成后再对外登记。
func (o *rtspOutput) AddTrackCompleted() { o.src.SetOrigin(o.mux.Origin()) }

// InputFrame 按官方 RtspMediaSource::onWrite 逐包累计，包含四字节交织头。耗时与当前帧的分片数成正比。
func (o *rtspOutput) InputFrame(f media.Frame) bool {
	encode := o.encode[f.TrackIndex()]
	if encode == nil || !o.IsEnabled() {
		return false
	}
	for _, pkt := range encode(f) {
		o.src.AddBytes(pkt.Type, uint64(pkt.WireSize()))
		if o.started.Load() {
			continue
		}
		o.started.Store(true)
		if err := o.reg.Register(o.src); err != nil {
			slog.Warn("登记国标 RTSP 流失败", "stream", o.src.Tuple().Stream, "err", err)
			return false
		}
		select {
		case <-o.mux.Done():
			o.src.Unregister()
			return false
		default:
		}
	}
	return true
}

// ReaderCount 观看人数由播放端订阅的帧环汇总，统计输出不再重复计入。
func (o *rtspOutput) ReaderCount() int { return 0 }

// IsEnabled 按需输出也要先生成首包登记，之后只在有 RTSP 观众时继续打包。
func (o *rtspOutput) IsEnabled() bool {
	return !o.demand || !o.started.Load() || o.src.ReaderCount() > 0
}

// ResetTracks 清理旧配置，避免轨道更新后仍用上一组参数打包。
func (o *rtspOutput) ResetTracks() { clear(o.encode) }

// Close 只注销本输出持有的对象，避免关闭重建后的同名流。
func (o *rtspOutput) Close() { o.src.Unregister() }
