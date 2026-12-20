package webrtc

import (
	"log/slog"
	"slices"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/pion/rtcp"
	pion "github.com/pion/webrtc/v4"
)

// videoFeedbackInterval 与官方 WebRtcTransportImp::onSortedRtp 的视频反馈间隔一致。
const videoFeedbackInterval = 2 * time.Second

// requestKeyFrame 只向当前媒体源的发布连接请求关键帧，防止同名流重建后请求发给其他会话。
func (p *player) requestKeyFrame() {
	mux, err := media.MuxerFromSource(p.src)
	if err != nil {
		return
	}
	if pub, ok := mux.Origin().(*publisher); ok {
		pub.sendVideoFeedback(0)
	}
}

// sendVideoFeedback 使用推流侧的真实 SSRC，避免把播放器的独立 SSRC 传给编码器。
func (pub *publisher) sendVideoFeedback(bitrate uint64) {
	ssrc := pub.videoSSRC.Load()
	if ssrc == 0 {
		return
	}
	packets := []rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: ssrc}}
	if bitrate != 0 {
		packets = append(packets, &rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: float32(bitrate), SSRCs: []uint32{ssrc}})
	}
	if err := pub.pc.WriteRTCP(packets); err != nil {
		slog.Debug("WebRTC 发送视频反馈失败", "err", err)
	}
}

// videoBitrate 只有对端声明支持 goog-remb 时才下发固定码率，避免把不支持的反馈发给推流端。
func (pub *publisher) videoBitrate(codec pion.RTPCodecParameters) uint64 {
	if slices.Contains(codec.RTCPFeedback, pion.RTCPFeedback{Type: "goog-remb"}) {
		if pub.rembBitRate != nil {
			return *pub.rembBitRate
		}
		return pub.snap.Uint64(KeyRembBitRate)
	}
	return 0
}
