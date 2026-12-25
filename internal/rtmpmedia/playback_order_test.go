package rtmpmedia

import (
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestPlaybackTrackOrder 官方直推视频优先、代理音频优先，查询顺序始终音频优先。
func TestPlaybackTrackOrder(t *testing.T) {
	for _, tc := range []struct {
		name, pull string
		codec      media.CodecID
		config     []byte
		first      media.TrackType
	}{
		{"direct-h264", "", media.CodecH264, w.H264Config(), media.TrackVideo},
		{"direct-h265", "", media.CodecH265, w.H265ConfigEnhanced(), media.TrackVideo},
		{"proxy-h264", "rtmp://localhost:1935/live/origin", media.CodecH264, w.H264Config(), media.TrackAudio},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			s := newStream(NewRegistry(cfg), tc.name, cfg)
			s.pullURL = tc.pull
			for _, p := range []*rtmp.Packet{{Type: w.TypeVideo, Payload: tc.config}, {Type: w.TypeAudio, Payload: []byte{0xaf, 0, 0x11, 0x90}}} {
				if err := s.WritePacket(p); err != nil {
					t.Fatal(err)
				}
			}
			tracks := s.PlaybackTracks(true)
			if len(tracks) != 2 || tracks[0].Codec().TrackType() != tc.first {
				t.Fatalf("播放轨道编号顺序错误：%v", tracks)
			}
			query := s.Tracks(true)
			if len(query) != 2 || query[0].Codec() != media.CodecAAC || query[1].Codec() != tc.codec {
				t.Fatalf("查询轨道顺序改变：%v", query)
			}
		})
	}
}
