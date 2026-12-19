package rtsp

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/version"
)

// LiveSDP 使用服务端的直播标题，按官方顺序保留媒体段的编码参数与控制地址。
func LiveSDP(tracks []*SDPTrack) string {
	var b strings.Builder
	fmt.Fprintf(&b, "v=0\r\no=- 0 0 IN IP4 0.0.0.0\r\ns=Streamed by %s\r\nc=IN IP4 0.0.0.0\r\nt=0 0\r\na=range:npt=now-\r\na=control:*\r\n", version.ServerName())
	for _, t := range tracks {
		kind := "video"
		if t.Type == media.TrackAudio {
			kind = "audio"
		}
		fmt.Fprintf(&b, "m=%s 0 RTP/AVP %d\r\n", kind, t.PT)
		if t.Bandwidth != "" {
			fmt.Fprintf(&b, "b=%s\r\n", t.Bandwidth)
		}
		attrs := slices.Clone(t.attrs)
		slices.SortStableFunc(attrs, func(a, b sdpAttr) int { return strings.Compare(a.key, b.key) })
		for _, a := range attrs {
			if a.key == "control" {
				continue
			}
			b.WriteString("a=" + a.key)
			if a.value != "" {
				b.WriteString(":" + a.value)
			}
			b.WriteString("\r\n")
		}
		if t.Control != "" {
			b.WriteString("a=control:" + t.Control + "\r\n")
		}
	}
	return b.String()
}

// DecodeTrack 为支持解包的轨道保留 SDP 配置，后续可以继续从媒体帧更新统计。
func (t *SDPTrack) DecodeTrack(codec media.CodecID) (media.Track, error) {
	switch codec {
	case media.CodecH264:
		sps, pps := h264ParamSets(t.fmtpArgs())
		return media.NewH264Track(sps, pps, nil), nil
	case media.CodecH265:
		vps, sps, pps := h265ParamSets(t.fmtpArgs())
		return media.NewH265Track(vps, sps, pps, nil), nil
	case media.CodecAAC:
		return media.NewAACTrack(aacConfigFromFmtp(t.Fmtp), nil)
	}
	return nil, nil
}
