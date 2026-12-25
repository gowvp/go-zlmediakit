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

// playbackStream 优先取原生 RTP 环。RTMP 实时转协议共享源级打包器；点播及其他来源保持各会话独占。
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
	if s.vod == nil && s.source.OriginType() == media.OriginRTMPPush {
		return s.acquireBridge(mux, out)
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
	maker, err := rtp.NewMaker(rtp.MakerConfig{
		MTU: mtu, Seq: seq, PayloadType: uint8(desc.PT), SSRC: ssrc,
		SampleRate: uint32(desc.SampleRate), Interleaved: uint8(kind * 2),
	})
	if err != nil {
		return err
	}
	out.ssrc[kind] = ssrc
	out.encode[kind], out.encodeFlush[kind], err = desc.NewEncoder(maker, rtp.VideoOptions{StapA: srv.cfg.StapA, LowLatency: srv.cfg.LowLatency})
	return err
}

// startGate 是转封装起播的首包门。官方观众读共享 RTP 包环的 GOP 缓存，回放从关键帧包开始，
// 首个包必然是视频；Go 按会话各自打包，视频打包器要等下一个视频帧才出包，起播时音频包会
// 先于首个视频接入单元上线。有缓存可回放时先扣住音频，等音频要上线就把视频打包器里攒着的
// 接入单元冲出去，对齐官方的首包顺序；没有缓存（按需输出的首个观众）或没有视频轨道时不设门。
type startGate struct {
	s         *session
	videoSent bool
}

// newStartGate 没有视频轨道或没有缓存可回放时不设门，直接放行所有帧。
func newStartGate(s *session, replay int) *startGate {
	return &startGate{s: s, videoSent: replay == 0 || s.stream.encode[media.TrackVideo] == nil}
}

// before 在发送一帧前调用：音频要上线而视频还没发出过包时，先把视频打包器攒着的接入单元冲出去。
func (g *startGate) before(f media.Frame) error {
	if g.videoSent || f.Codec.TrackType() != media.TrackAudio {
		return nil
	}
	g.videoSent = true
	flush := g.s.stream.encodeFlush[media.TrackVideo]
	if flush == nil {
		return nil
	}
	for _, p := range flush() {
		g.s.stream.latest[p.Type].Store(p)
		key := p.Type == media.TrackVideo && p.KeyStart
		if err := g.s.sendCached(p, key); err != nil {
			return err
		}
	}
	return nil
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
	gate := newStartGate(s, sub.ReplayLen())
	if sub.ColdReplayed() {
		if err := sendColdHistory(ctx, sub, s.sendFrame, s.flushColdVideo); err != nil {
			return
		}
		gate.videoSent = true
	}
	for {
		select {
		case <-ctx.Done():
			return
		case item, ok := <-sub.C():
			if !ok {
				return
			}
			waitH264 = waitH264 && !item.Key
			if waitH264 && item.Data.Value().Codec == media.CodecH264 {
				continue
			}
			if gate.before(item.Data.Value()) != nil {
				return
			}
			if s.sendFrame(item.Data.Value()) != nil {
				return
			}
		}
	}
}

// encodeFrame 只打包 SDP 宣告的编码，直播和点播使用相同的 RTP 分片规则。
func (s *session) encodeFrame(f media.Frame) []*rtp.Packet {
	return s.stream.encodeFrame(f)
}

// encodeFrame 对共享转协议的一帧执行RTP编码并分发输出。
func (l *live) encodeFrame(f media.Frame) []*rtp.Packet {
	kind := f.Codec.TrackType()
	if kind != media.TrackAudio && kind != media.TrackVideo {
		return nil
	}
	encode := l.encode[kind]
	if encode == nil {
		return nil
	}
	return encode(f.RTSPFrame())
}

// sendFrame 把一帧打包后逐包经合并写缓冲发送。
func (s *session) sendFrame(f media.Frame) error {
	for i, p := range s.encodeFrame(f) {
		s.stream.latest[p.Type].Store(p)
		if err := s.sendCached(p, packetKey(f, i, p)); err != nil {
			return err
		}
	}
	return nil
}

// packetKey 判断第 i 个包是不是关键帧的第一个包，和官方 RtspMuxer 传给合并写缓冲的标记一致。
// H.264、H.265 打包器延后一帧出包，标记由打包器随包带出；其他视频编码立即出包，按输入帧判断。
func packetKey(f media.Frame, i int, p *rtp.Packet) bool {
	if p.Type != media.TrackVideo {
		return false
	}
	if f.Codec == media.CodecH264 || f.Codec == media.CodecH265 {
		return p.KeyStart
	}
	return i == 0 && f.IsKey()
}

// sendCached 让包先进合并写缓冲，缓冲刷出一批时才真正发送。
func (s *session) sendCached(p *rtp.Packet, key bool) error {
	items := s.stream.cache.input(p, key, s.srv.merge())
	if len(items) == 0 {
		return nil
	}
	return s.sendBatch(batchPackets(items))
}
