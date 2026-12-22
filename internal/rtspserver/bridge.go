package rtspserver

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// playbackStream 优先取原生 RTP 环。转协议时每个会话独占打包器，避免共享序号或暂停状态。
func (s *session) playbackStream() *live {
	if stream, ok := s.source.Attachment().(*live); ok {
		return stream
	}
	mux, err := media.MuxerFromSource(s.source)
	if err != nil {
		return nil
	}
	out := &live{tracks: rtsp.SourceTracks(s.source, s.srv.cfg.StapA)}
	if len(out.tracks) == 0 {
		return nil
	}
	out.sdp = rtsp.LiveSDP(out.tracks)
	if duration := mux.DurationSec(); duration > vodMinDuration && s.source.OriginType() == media.OriginMP4VOD {
		s.vod = mux
		out.sdp = strings.Replace(out.sdp, "a=range:npt=now-", fmt.Sprintf("a=range:npt=0-%g", duration), 1)
	}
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
	ssrc := out.ssrc[kind]
	var seq uint16
	if ssrc == 0 {
		ssrc = (rand.Uint32()|1)*2 + uint32(kind)
	} else if prev := out.latest[kind].Load(); prev != nil {
		// 跳转后不能发送打包器中未发出的旧帧，重建时延续原有同步源和序号。
		seq = prev.Seq() + 1
	}
	maker, err := rtp.NewMaker(rtp.MakerConfig{MTU: mtu, Seq: seq, PayloadType: uint8(desc.PT), SSRC: ssrc,
		SampleRate: uint32(desc.SampleRate), Interleaved: uint8(kind * 2)})
	if err != nil {
		return err
	}
	out.ssrc[kind] = ssrc
	out.encode[kind], err = desc.NewEncoder(maker, rtp.VideoOptions{StapA: srv.cfg.StapA, LowLatency: srv.cfg.LowLatency})
	return err
}

// sendFrames 订阅推流进程中的帧缓存，播放结束即退订，推流结束同步关闭播放连接。
func (s *session) sendFrames(ctx context.Context) {
	mux, err := media.MuxerFromSource(s.source)
	if err != nil {
		s.srv.log.Debug("RTSP 播放源已不可用", "err", err)
		return
	}
	// 关闭直通的 WebRTC 按需输出可能从 GOP 中间开始。先让音频通过，
	// H.264 等到帧环标记的下一组参数集再发送，避免解码器先收到缺少 PPS 的预测帧。
	waitH264 := mux.Option().RTSPDemand && s.source.OriginType() == media.OriginRTCPush
	sub := mux.SubscribeLive(media.SchemaRTSP)
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case item, ok := <-sub.C():
			if !ok {
				return
			}
			waitH264 = waitH264 && !item.Key
			if waitH264 && item.Data.Codec == media.CodecH264 {
				continue
			}
			if s.sendFrame(item.Data) != nil {
				return
			}
		}
	}
}

// encodeFrame 只打包 SDP 宣告的编码，直播和点播使用相同的 RTP 分片规则。
func (s *session) encodeFrame(f media.Frame) []*rtp.Packet {
	kind := f.Codec.TrackType()
	if kind != media.TrackAudio && kind != media.TrackVideo {
		return nil
	}
	encode := s.stream.encode[kind]
	if encode == nil {
		return nil
	}
	return encode(f)
}

// sendFrame 分片后每个 RTP 包仍走同一套 TCP 或 UDP 发送逻辑。
func (s *session) sendFrame(f media.Frame) error {
	for _, p := range s.encodeFrame(f) {
		s.stream.latest[p.Type].Store(p)
		if err := s.send(p); err != nil {
			return err
		}
	}
	return nil
}
