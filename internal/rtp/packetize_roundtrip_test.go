package rtp_test

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// goldenClock 在外部测试包里解析金样的第一条媒体轨，避免 rtp 的包内测试绕经 rtsp 导入自身。
func goldenClock(raw string) uint32 {
	sdp := rtsp.ParseSDP(raw)
	return uint32(sdp.Tracks[1].SampleRate)
}

// TestVideoRoundTripGolden 用金样的 SDP 时钟重放视频包，检查往返结果是否与官方版一致。
func TestVideoRoundTripGolden(t *testing.T) {
	rtp.CheckVideoRoundTripGolden(t, goldenClock)
}

// TestAudioRoundTripGolden 用金样的 SDP 时钟重放音频包，检查不同采样率下的打包结果。
func TestAudioRoundTripGolden(t *testing.T) {
	rtp.CheckAudioRoundTripGolden(t, goldenClock)
}
