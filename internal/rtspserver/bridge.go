package rtspserver

import (
	"context"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// playbackTrack 在推流端的锁内一次性获取参数，避免从正在更新的轨道分次读取。
type playbackTrack interface {
	PlaybackConfig() (media.TrackInfo, int, [][]byte)
}

// playbackStream 优先取原生 RTP 环。转协议时每个会话独占打包器，避免共享序号或暂停状态。
func (s *session) playbackStream() *live {
	if stream, ok := s.source.Attachment().(*live); ok {
		return stream
	}
	if _, err := media.MuxerFromSource(s.source); err != nil {
		return nil
	}
	var body strings.Builder
	tracks := s.source.Tracks(true)
	// RTMP 查询结果是音频在前，播放时按视频、音频排列，最多两条。
	index := 0
	for _, track := range slices.Backward(tracks) {
		tr, ok := track.(playbackTrack)
		if !ok {
			continue
		}
		info, bitrate, params := tr.PlaybackConfig()
		if !(rtsp.MediaDescription{StapA: s.srv.cfg.StapA}).WriteMedia(&body, index, info, bitrate, params) {
			continue
		}
		index++
	}
	if index == 0 {
		return nil
	}
	out := &live{tracks: rtsp.ParseSDP(body.String()).AvailableTracks()}
	out.sdp = rtsp.LiveSDP(out.tracks)
	for _, desc := range out.tracks {
		if err := s.srv.packetizer(out, desc); err != nil {
			s.srv.log.Debug("RTSP 打包器初始化失败", "err", err)
			return nil
		}
	}
	return out
}

// packetizer 让打包器和 SETUP 使用相同的 SSRC，视频取偶数，音频取奇数。
func (srv *Server) packetizer(out *live, desc *rtsp.SDPTrack) error {
	kind := desc.Type
	mtu := srv.cfg.VideoMTU
	if kind == media.TrackAudio {
		mtu = srv.cfg.AudioMTU
	}
	ssrc := (rand.Uint32()|1)*2 + uint32(kind)
	maker, err := rtp.NewMaker(rtp.MakerConfig{MTU: mtu, PayloadType: uint8(desc.PT), SSRC: ssrc,
		SampleRate: uint32(desc.SampleRate), Interleaved: uint8(kind * 2)})
	if err != nil {
		return err
	}
	out.ssrc[kind] = ssrc
	if kind == media.TrackVideo {
		out.encode[kind] = rtp.NewH264Encoder(maker, rtp.VideoOptions{StapA: srv.cfg.StapA, LowLatency: srv.cfg.LowLatency}).Input
	} else {
		out.encode[kind] = rtp.NewAACEncoder(maker).Input
	}
	return nil
}

// sendFrames 订阅推流进程中的帧缓存，播放结束即退订，推流结束同步关闭播放连接。
func (s *session) sendFrames(ctx context.Context) {
	sub := s.source.SubscribeRTP()
	if sub == nil {
		s.Close()
		return
	}
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case item, ok := <-sub.C():
			if !ok || s.sendFrame(item.Data) != nil {
				s.Close()
				return
			}
		}
	}
}

// sendFrame 只打包 SDP 宣告的编码，分片后每个 RTP 包仍走同一套 TCP 或 UDP 发送逻辑。
func (s *session) sendFrame(f media.Frame) error {
	if f.Codec != media.CodecH264 && f.Codec != media.CodecAAC {
		return nil
	}
	encode := s.stream.encode[f.Codec.TrackType()]
	if encode == nil {
		return nil
	}
	for _, p := range encode(f) {
		s.stream.latest[p.Type].Store(p)
		if err := s.send(p); err != nil {
			return err
		}
	}
	return nil
}
