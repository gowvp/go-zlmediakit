package webrtc

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/pion/sdp/v3"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// rtspMedia 按官方 RtcSession::toRtspSdp 的做法，把应答里实际启用的音视频段改写成 RTSP 播放用的媒体段：
// 每段只留协商出的首选编码的 rtpmap 和 fmtp，协议是 RTP/AVP，control 是 trackID=<该段在启用段里的序号>，
// 并带上和应答一致的 extmap。官方对外列出的顺序是视频在前、音频在后；同一类型有多个启用段时只保留最后一个
// （RtspMediaSource::setSdp 经 SdpParser::toString 的结果），序号仍按所有启用段计数。没有可用媒体时返回空串。
func (pub *publisher) rtspMedia(offer *sdp.SessionDescription, cfg Settings) string {
	last := map[media.TrackType]int{}
	index := map[int]int{}
	n := 0
	for i, tr := range pub.plans {
		if !tr.active || i >= len(offer.MediaDescriptions) {
			continue
		}
		last[tr.codec.TrackType()] = i
		index[i] = n
		n++
	}
	var video, audio strings.Builder
	for i, tr := range pub.plans {
		kind := tr.codec.TrackType()
		if !tr.active || i >= len(offer.MediaDescriptions) || last[kind] != i {
			continue
		}
		out := &video
		if kind == media.TrackAudio {
			out = &audio
		}
		tr.writeRTSPMedia(out, offer.MediaDescriptions[i], cfg, index[i])
	}
	return video.String() + audio.String()
}

// writeRTSPMedia 写出一个 RTSP 媒体段，extmap、rtpmap 和 fmtp 与应答里公布的完全一致。
func (tr *playTrack) writeRTSPMedia(b *strings.Builder, md *sdp.MediaDescription, cfg Settings, index int) {
	pt := strconv.Itoa(int(tr.plan.PayloadType))
	fmt.Fprintf(b, "m=%s 0 RTP/AVP %s\r\n", md.MediaName.Media, pt)
	writeExtmaps(b, md, cfg.RembBitRate == 0)
	fmt.Fprintf(b, "a=rtpmap:%s %s\r\n", pt, tr.rtpmapDesc())
	if fmtp := tr.formatParams(md, cfg); fmtp != "" {
		fmt.Fprintf(b, "a=fmtp:%s %s\r\n", pt, fmtp)
	}
	fmt.Fprintf(b, "a=control:trackID=%d\r\n", index)
}

// rtpmapDesc 返回 rtpmap 里「编码/时钟/参数」部分，应答和 RTSP 描述共用，保证两处文字一致。
func (tr *playTrack) rtpmapDesc() string {
	desc := tr.plan.Name + "/" + strconv.Itoa(int(tr.plan.ClockRate))
	if tr.plan.EncodingParameters == "" && (tr.plan.Name == "PCMA" || tr.plan.Name == "PCMU") {
		desc += "/1"
	}
	if tr.plan.EncodingParameters != "" {
		desc += "/" + tr.plan.EncodingParameters
	}
	return desc
}

// RTSPMedia 实现 rtsp.MediaProvider：RTSP 播放直接使用协商应答里的编码描述，会话结束后仍返回最后一次协商的结果。
func (pub *publisher) RTSPMedia() string { return pub.rtspSDP }

// PlaybackTracks 实现 rtsp 包的轨道快照接口：关闭 rtsp.directProxy 后，RTSP 播放描述由复用器里的轨道生成，
// 和官方由 RtspMuxer 生成描述的做法一致。
func (pub *publisher) PlaybackTracks(ready bool) []media.Track {
	return pub.mux.Sink().PlaybackTracks(ready)
}
