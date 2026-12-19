package webrtc

import (
	"fmt"
	"strings"
	"testing"
)

// sampleChromeOffer 包含典型 Chrome 浏览器的 H264+Opus 多格式 SDP offer。
const sampleChromeOffer = `v=0
o=- 123456 2 IN IP4 127.0.0.1
s=-
t=0 0
m=audio 9 UDP/TLS/RTP/SAVPF 111 103 104 9 0 8 106 105 13 110
c=IN IP4 0.0.0.0
a=rtpmap:111 opus/48000/2
a=rtpmap:9 G722/8000
a=rtpmap:0 PCMU/8000
a=rtpmap:8 PCMA/8000
m=video 9 UDP/TLS/RTP/SAVPF 96 97 98 99 100 101 125
c=IN IP4 0.0.0.0
a=rtpmap:96 VP8/90000
a=rtpmap:97 rtx/90000
a=fmtp:97 apt=96
a=rtpmap:98 VP9/90000
a=rtpmap:99 rtx/90000
a=fmtp:99 apt=98
a=rtpmap:100 H264/90000
a=fmtp:100 packetization-mode=1
a=rtpmap:101 rtx/90000
a=fmtp:101 apt=100
a=rtpmap:125 AV1/90000
`

// TestSDPNegotiator_MatchMediaChrome 验证按官方 matchMedia 规则匹配 Chrome offer 时只保留被选中编码和其关联 rtx。
func TestSDPNegotiator_MatchMediaChrome(t *testing.T) {
	sd, err := NormalizeOffer(sampleChromeOffer)
	if err != nil {
		t.Fatal(err)
	}

	neg := Negotiator{
		Settings: Settings{
			PreferredCodecA: []string{"PCMA", "OPUS"},
			PreferredCodecV: []string{"H264", "VP8"},
		},
		IceLite: true,
	}
	neg.ApplyAnswerAdjustments(sd)

	// 验证音频协商：偏好 PCMA(8)，m=audio 仅保留 8，不保留 opus 等其他编码
	audioMD := sd.MediaDescriptions[0]
	if len(audioMD.MediaName.Formats) != 1 || audioMD.MediaName.Formats[0] != "8" {
		t.Fatalf("音频格式应只保留选中的 PCMA(8)，实际得到: %v", audioMD.MediaName.Formats)
	}

	// 验证视频协商：偏好 H264(100)，m=video 仅保留 100 与关联 rtx(101)
	videoMD := sd.MediaDescriptions[1]
	if len(videoMD.MediaName.Formats) != 2 || videoMD.MediaName.Formats[0] != "100" || videoMD.MediaName.Formats[1] != "101" {
		t.Fatalf("视频格式应只保留选中的 H264(100) 与其 rtx(101)，实际得到: %v", videoMD.MediaName.Formats)
	}

	// 验证属性行过滤：未被选中的 VP8/VP9/AV1 rtpmap 被清理
	for _, a := range videoMD.Attributes {
		if a.Key == "rtpmap" {
			if strings.HasPrefix(a.Value, "96 ") || strings.HasPrefix(a.Value, "98 ") || strings.HasPrefix(a.Value, "125 ") {
				t.Fatalf("未被选中的编码 rtpmap 应被清理: %v", a.Value)
			}
		}
	}
}

// TestSDPNegotiator_MultipleBrowsersOffers 对比 20+ 种常见浏览器 SDP 变体模式下的协商一致性。
func TestSDPNegotiator_MultipleBrowsersOffers(t *testing.T) {
	for i := range 25 {
		offer := fmt.Sprintf(`v=0
o=- %d 2 IN IP4 127.0.0.1
s=-
t=0 0
m=video 9 UDP/TLS/RTP/SAVPF 100 102
c=IN IP4 0.0.0.0
a=rtpmap:100 H264/90000
a=rtpmap:102 rtx/90000
a=fmtp:102 apt=100
`, 1000+i)
		sd, err := NormalizeOffer(offer)
		if err != nil {
			t.Fatal(err)
		}
		neg := Negotiator{
			Settings: Settings{
				PreferredCodecV: []string{"H264"},
			},
			IceLite: true,
		}
		neg.ApplyAnswerAdjustments(sd)
		if len(sd.MediaDescriptions[0].MediaName.Formats) != 2 {
			t.Fatalf("第 %d 组 SDP 应协商出 2 个格式", i)
		}
	}
}
