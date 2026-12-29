package rtspserver

import (
	"errors"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// extraDecoder 给每条扩展轨道分配独立的重组缓冲，沿用 RTP 层的坏包和丢包处理。
func extraDecoder(codec media.CodecID) func(*rtp.Packet) []media.Frame {
	switch codec {
	case media.CodecG711A, media.CodecG711U:
		return rtp.NewCommonDecoder(codec).Input
	case media.CodecOpus:
		return rtp.NewOpusDecoder().Input
	case media.CodecL16:
		return rtp.NewL16Decoder().Input
	case media.CodecMP2A:
		return rtp.NewMP2ADecoder().Input
	case media.CodecMP3:
		return rtp.NewMP3Decoder().Input
	case media.CodecVP8:
		return rtp.NewVP8Decoder().Input
	case media.CodecVP9:
		return rtp.NewVP9Decoder().Input
	case media.CodecAV1:
		return rtp.NewAV1Decoder().Input
	case media.CodecMP2V:
		return new(rtp.MP2VDecoder).Input
	case media.CodecJPEG:
		return rtp.NewJPEGDecoder().Input
	}
	return nil
}

// newTrack 为收包统计和转协议输出分别建轨，避免并发共享解码状态。
func (tr *transport) newTrack() (media.Track, error) {
	info := tr.rec.Info()
	if tr.rec.extra == nil {
		return tr.desc.DecodeTrack(info.CodecID)
	}
	return media.NewFactory().NewTrack(info.CodecID, media.TrackParams{SampleRate: info.SampleRate, Channels: info.Channels, SampleBit: info.SampleBit}, nil)
}

// remuxOutput 复用 Sink 的轨道就绪判断和有界缓存。首帧带来的配置到齐后，播放和转推共用同一份描述。
type remuxOutput struct {
	pub    *publication
	body   strings.Builder
	count  int
	failed bool
}

// initRemux 只为本次会话缓存实际收到的帧。完整 SDP 也不能占用流名，更不能启动转推或录制。
func (s *session) initRemux() error {
	p := s.stream.pub
	o := &remuxOutput{pub: p}
	if s.srv.cfg.MuxerConfig == nil {
		return errors.New("RTSP 重新封装缺少媒体轨道配置")
	}
	cfg := s.srv.cfg.MuxerConfig()
	cfg.Sink.EnableAudio = s.option.EnableAudio
	p.readySink = media.NewSink(cfg.Sink, media.SinkHandler{
		OnTrackReady: o.addTrack, OnAllTrackReady: o.publish, OnFrame: o.forward,
	}, cfg.Clock)
	// 这里只收真实输入，补静音由登记成功后的协议输出处理。
	p.readySink.SetMuteAudio(false)
	for _, tr := range s.tracks {
		if t := tr.rec.track; t != nil {
			p.readySink.AddTrack(t)
		}
	}
	return p.readySink.AddTrackCompleted()
}

// addTrack 按收到媒体的次序收集实际轨道参数，MPEG 音频的 RTP 时钟与采样率分别处理。
func (o *remuxOutput) addTrack(track media.Track) {
	info := track.Info()
	var params [][]byte
	switch t := track.(type) {
	case interface{ ConfigFrames() []media.Frame }:
		for _, f := range t.ConfigFrames() {
			params = append(params, f.Payload())
		}
	case *media.AACTrack:
		params = [][]byte{t.Config()}
	}
	if info.CodecID == media.CodecMP2A {
		info.SampleRate = 90000
	}
	desc := rtsp.MediaDescription{StapA: o.pub.current.Load().srv.cfg.StapA}
	if desc.WriteMedia(&o.body, o.count, info, 0, params) {
		o.count++
	}
}

// publish 注册表原子选择第一个就绪的同名来源，随后才允许创建文件和其他协议输出。
func (o *remuxOutput) publish(_ []media.Track) {
	s := o.pub.current.Load()
	if err := s.prepareRemux(o.body.String()); err != nil {
		o.stop(err)
		return
	}
	o.pub.registered = true
	if err := o.pub.initOutputs(s); err != nil {
		o.stop(err)
	}
}

// stop 只断开当前失败的发布者。Sink 的回调串行执行，后续缓存回放也要跳过这个来源。
func (o *remuxOutput) stop(err error) {
	o.failed = true
	s := o.pub.current.Load()
	s.srv.log.Debug("RTSP 重新封装停止", "stream", s.info.Stream, "err", err)
	s.Close()
}

// prepareRemux 在发布前一次性设置轨道、描述和打包器，避免 API 可见时播放或转推仍沿用推流端的旧参数。
func (s *session) prepareRemux(body string) error {
	tracks := rtsp.ParseSDP(body).AvailableTracks()
	if len(tracks) == 0 {
		return errors.New("RTSP 推流没有可重新封装的轨道")
	}
	// 官方 SdpParser::toString 总是先列视频，保留 RtspMuxer 按就绪次序分配的 PT 和 trackID。
	// AvailableTracks 每种媒体最多保留一条，交换描述不会改变发送通道。
	if len(tracks) == 2 && tracks[0].Type == media.TrackAudio {
		tracks[0], tracks[1] = tracks[1], tracks[0]
	}
	for _, track := range tracks {
		if err := s.srv.packetizer(s.stream, track); err != nil {
			return err
		}
	}
	s.stream.tracks = tracks
	s.stream.sdp = rtsp.LiveSDP(tracks)
	return s.srv.cfg.Media.Register(s.source)
}

// forward 把就绪前的缓存和之后的实时帧只分发给赢家。RTSP 沿用原帧时间戳，不经过转协议时钟修正。
func (o *remuxOutput) forward(f media.Frame) {
	if o.failed {
		return
	}
	s := o.pub.current.Load()
	s.repack(f)
	if m := o.pub.Muxer(); m != nil {
		if _, err := m.Sink().InputFrame(f); err != nil {
			o.stop(err)
		}
	}
}

// repack 由来源统一打包，所有观看者共享相同的包和序号。
func (s *session) repack(f media.Frame) {
	l := s.stream
	for i, p := range l.encodeFrame(f) {
		l.latest[p.Type].Store(p)
		l.cache.writeToGroup(l.packets, p, packetKey(f, i, p), s.srv.merge(), l.encode[media.TrackVideo] == nil)
	}
}
