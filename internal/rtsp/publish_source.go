package rtsp

import (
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

// SourceTracks 在源的锁内取配置，让播放和推流共用同一份轨道描述。
func SourceTracks(src *media.Source, stapA bool) []*SDPTrack {
	var body strings.Builder
	tracks := src.Tracks(true)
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
	var frames <-chan ring.Item[media.Frame]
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
			if err := s.sendFrame(c, item.Data); err != nil {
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
