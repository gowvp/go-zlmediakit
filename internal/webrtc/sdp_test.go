package webrtc

import (
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/pion/sdp/v3"
)

// TestParseCodecList 核对逗号分隔编码列表的拆分与大写规则。
func TestParseCodecList(t *testing.T) {
	got := ParseCodecList(" PCMA,PCMU, opus ,mpeg4-generic ")
	if len(got) != 4 || got[2] != "OPUS" {
		t.Fatalf("%v", got)
	}
}

const testOfferAudio = "v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n" +
	"m=audio 9 UDP/TLS/RTP/SAVPF 0 8\r\nc=IN IP4 0.0.0.0\r\n" +
	"a=rtpmap:0 PCMU/8000\r\na=rtpmap:8 PCMA/8000\r\na=sendrecv\r\n"

// TestFirstAudioCodecName_Preference offer 里应按偏好顺序选中音频编码名。
func TestFirstAudioCodecName_Preference(t *testing.T) {
	offer, err := NormalizeOffer(testOfferAudio)
	if err != nil {
		t.Fatal(err)
	}
	name := FirstAudioCodecName(offer, []string{"PCMA", "PCMU"})
	if name != "PCMA" {
		t.Fatalf("got %s want PCMA", name)
	}
}

// TestApplyAnswerAdjustments_IceLiteAndReorder 应答应插入 ice-lite 并重排 PCMA 优先。
func TestApplyAnswerAdjustments_IceLiteAndReorder(t *testing.T) {
	offer, err := NormalizeOffer(testOfferAudio)
	if err != nil {
		t.Fatal(err)
	}
	// 构造简易 answer：复制 offer 的 audio 段
	answer := &sdp.SessionDescription{
		Version:           0,
		MediaDescriptions: []*sdp.MediaDescription{offer.MediaDescriptions[0]},
	}
	n := Negotiator{
		Settings: LoadSettings(config.New().Snapshot()),
		IceLite:  true,
	}
	n.ApplyAnswerAdjustments(answer)
	if !hasAttr(answer.Attributes, "ice-lite") {
		t.Fatal("session missing ice-lite")
	}
	if !hasAttr(answer.MediaDescriptions[0].Attributes, "ice-lite") {
		t.Fatal("media missing ice-lite")
	}
	// 默认偏好 PCMA 在前
	if answer.MediaDescriptions[0].MediaName.Formats[0] != "8" {
		t.Fatalf("formats=%v", answer.MediaDescriptions[0].MediaName.Formats)
	}
}

// TestApplyBitrateFMTP 视频 fmtp 应写入 x-google-max-bitrate。
func TestApplyBitrateFMTP(t *testing.T) {
	md := &sdp.MediaDescription{
		MediaName: sdp.MediaName{Media: "video", Formats: []string{"96"}},
		Attributes: []sdp.Attribute{
			{Key: "rtpmap", Value: "96 H264/90000"},
		},
	}
	answer := &sdp.SessionDescription{MediaDescriptions: []*sdp.MediaDescription{md}}
	n := Negotiator{
		Settings: Settings{
			PreferredCodecV: []string{"H264"},
			MaxBitrate:      2000,
			StartBitrate:    500,
		},
	}
	n.ApplyAnswerAdjustments(answer)
	found := false
	for _, a := range md.Attributes {
		if a.Key == "fmtp" && strings.Contains(a.Value, "x-google-max-bitrate=2000") {
			found = true
		}
	}
	if !found {
		t.Fatalf("attrs=%v", md.Attributes)
	}
}
