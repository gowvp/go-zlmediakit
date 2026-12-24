package rtsp

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// playbackTrack 在推流端的锁内一次性获取参数，避免从正在更新的轨道分次读取。
type playbackTrack interface {
	PlaybackConfig() (media.TrackInfo, int, [][]byte)
}

// MediaProvider 由自己决定 RTSP 媒体段描述的来源实现，例如 WebRTC 推流按应答里协商好的编码和参数给出，
// 而不是从轨道里重新推算；返回的文本只含 m= 段，没有可用媒体时返回空串。
type MediaProvider interface {
	RTSPMedia() string
}

// playbackProvider 由轨道没有实现 PlaybackConfig 的来源实现，例如 WebRTC 推流：
// 在来源自己的输入锁内给出带参数快照的轨道，顺序就是编号顺序，RTSP 才能按复用器的规则生成描述。
type playbackProvider interface {
	PlaybackTracks(ready bool) []media.Track
}

// sourceOrigin 取源所属复用器的来源，没有复用器时返回空。
func sourceOrigin(src *media.Source) media.Origin {
	mux, err := media.MuxerFromSource(src)
	if err != nil {
		return nil
	}
	return mux.Origin()
}

// providedTracks 取来源自己提供的媒体段描述，来源没有提供或没有可用媒体时返回空。
func providedTracks(src *media.Source) []*SDPTrack {
	p, ok := sourceOrigin(src).(MediaProvider)
	if !ok {
		return nil
	}
	return ParseSDP(p.RTSPMedia()).AvailableTracks()
}

// SourceTracks 在源的锁内取配置，让播放和推流共用同一份轨道描述；来源自带媒体段描述时直接采用。
func SourceTracks(src *media.Source, stapA bool) []*SDPTrack {
	if tracks := providedTracks(src); len(tracks) > 0 {
		return tracks
	}
	var body strings.Builder
	tracks := src.Tracks(true)
	if p, ok := sourceOrigin(src).(playbackProvider); ok {
		// 返回的顺序就是编号顺序，下面从后往前取，所以先反过来。
		tracks = p.PlaybackTracks(true)
		slices.Reverse(tracks)
	}
	// RTMP 查询结果是音频在前，播放时按视频、音频排列，最多两条。
	indexes := make(map[media.TrackType]int)
	for _, track := range slices.Backward(tracks) {
		kind := track.Codec().TrackType()
		if _, added := indexes[kind]; added {
			continue
		}
		tr, ok := track.(playbackTrack)
		if !ok {
			continue
		}
		info, bitrate, params := tr.PlaybackConfig()
		if !(MediaDescription{StapA: stapA}).WriteMedia(&body, len(indexes), info, bitrate, params) {
			continue
		}
		indexes[kind] = media.TrackIndex(track)
	}
	if len(indexes) == 0 {
		return nil
	}
	out := ParseSDP(body.String()).AvailableTracks()
	for _, tr := range out {
		tr.sourceIndex = indexes[tr.Type]
	}
	// 编号可能是音频在前，但官方输出的描述里视频段总在音频段前面。
	slices.SortStableFunc(out, func(a, b *SDPTrack) int { return cmp.Compare(a.Type, b.Type) })
	return out
}

// packetSource 直接复用原生 RTP 包，转协议的流则从媒体帧环取样。
type packetSource interface {
	SubscribePackets() ([]*SDPTrack, *ring.Subscriber[*rtp.Packet])
}

// PushSource 为一次发布独占订阅，握手失败和连接取消都及时释放读者。
func (p *Pusher) PushSource(ctx context.Context, src *media.Source) error {
	stream := &publishStream{}
	if native, ok := src.Attachment().(packetSource); ok {
		src.AddReader()
		defer src.RemoveReader()
		stream.tracks, stream.packets = native.SubscribePackets()
		defer stream.packets.Close()
	} else {
		stream.tracks = SourceTracks(src, true)
		stream.input = src.SubscribeRTP()
		if stream.input == nil {
			return errors.New("rtsp: 源不可订阅")
		}
		defer stream.input.Close()
	}
	if len(stream.tracks) == 0 {
		return errors.New("rtsp: 源没有配置帧")
	}
	return p.run(ctx, stream, nil)
}

// sendLocal 每次只读实际订阅的那一条队列。任意一端断开都立即退出。
func (s *publishStream) sendLocal(ctx context.Context, c *publishConn) error {
	var packets <-chan ring.Item[*rtp.Packet]
	var frames <-chan ring.Item[media.FrameRef]
	if s.packets != nil {
		packets = s.packets.C()
	} else {
		frames = s.input.C()
	}
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case item, ok := <-packets:
			if !ok {
				return s.packets.Err()
			}
			p := item.Data
			if err := s.channels[p.Type].writePacket(c, p); err != nil {
				return err
			}
		case item, ok := <-frames:
			if !ok {
				return s.input.Err()
			}
			if err := s.sendFrame(c, item.Data.Value()); err != nil {
				return err
			}
		}
	}
}

// sendFrame 仅对 SDP 已宣告的音视频打包，避免用没有协商的类型索引通道。
func (s *publishStream) sendFrame(c *publishConn, f media.Frame) error {
	kind := f.Codec.TrackType()
	if kind != media.TrackAudio && kind != media.TrackVideo {
		return nil
	}
	tr := s.channels[kind]
	if tr == nil {
		return nil
	}
	for _, p := range tr.encode(f) {
		if err := tr.writePacket(c, p); err != nil {
			return err
		}
	}
	return nil
}
