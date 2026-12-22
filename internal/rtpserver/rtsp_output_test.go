package rtpserver

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestRTSPOutputAddTrack 覆盖：国标收流能解出的每种编码（含纯音频的 Opus），都要能在 RTSP 输出里建出打包器，
// 否则只有音频的流永远不会对外登记，查询在线状态一直是 false。
func TestRTSPOutputAddTrack(t *testing.T) {
	t.Parallel()
	for _, codec := range []media.CodecID{media.CodecH264, media.CodecH265, media.CodecAAC, media.CodecG711A, media.CodecG711U, media.CodecOpus} {
		t.Run(codec.Name(), func(t *testing.T) {
			t.Parallel()
			track, err := media.NewFactory().NewTrack(codec, media.TrackParams{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			o := &rtspOutput{
				cfg:    config.New().Snapshot(),
				src:    media.NewSource(media.SchemaRTSP, media.MediaTuple{App: "rtp", Stream: "t"}, false, nil),
				encode: make(map[int]func(media.Frame) []*rtp.Packet),
			}
			if !o.AddTrack(track) {
				t.Fatalf("%s 轨道应能建出 RTSP 打包器", codec.Name())
			}
			if len(o.encode) != 1 {
				t.Fatalf("应登记一个打包器，实际 %d 个", len(o.encode))
			}
		})
	}
}
