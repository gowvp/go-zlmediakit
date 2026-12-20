package webrtc

import (
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/pion/sdp/v3"
)

// TestPushCodec 用顺序相反的 offer 和配置区分偏好选择与首项回退，未协商的轨道不能注册。
func TestPushCodec(t *testing.T) {
	for _, tc := range []struct {
		name, prefs, direction string
		want                   media.CodecID
	}{
		{"缺少交集", "opus", "sendonly", media.CodecInvalid},
		{"禁用", "PCMA", "inactive", media.CodecInvalid},
		{"方向错误", "PCMA", "recvonly", media.CodecInvalid},
		{"优先A律", "PCMA,PCMU", "sendrecv", media.CodecG711A},
		{"优先U律", "PCMU,PCMA", "sendonly", media.CodecG711U},
	} {
		t.Run(tc.name, func(t *testing.T) {
			offer, err := NormalizeOffer(strings.Replace(testOfferAudio, "sendrecv", tc.direction, 1))
			if err != nil {
				t.Fatal(err)
			}
			tr := pushTrack(offer, offer.MediaDescriptions[0], Settings{PreferredCodecA: ParseCodecList(tc.prefs)})
			if tr.active != (tc.want != media.CodecInvalid) || tr.active && tr.codec != tc.want {
				t.Fatalf("active=%v codec=%v want=%v", tr.active, tr.codec, tc.want)
			}
		})
	}
}

// proxyCodecOrigin 只暴露源上的轨道，验证不支持的媒体不会发起网络连接。
type proxyCodecOrigin struct {
	media.Origin
	tracks []media.Track
}

// Tracks 返回测试指定的轨道，模拟已登记但没有可用编码的源。
func (o proxyCodecOrigin) Tracks(bool) []media.Track { return o.tracks }

// TestProxyCodec 保证无轨道和没有共同编码的源都不提前报告代理成功。
func TestProxyCodec(t *testing.T) {
	aac, err := media.NewAACTrack([]byte{0x12, 0x10}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tracks := range [][]media.Track{nil, {aac}} {
		src := media.NewSource("rtsp", media.MediaTuple{}, false, nil)
		src.SetOrigin(proxyCodecOrigin{tracks: tracks})
		s := proxy.PushSession{Source: src, Published: func() { t.Error("没有可发送的轨道却报告发布成功") }}
		if err := PushSource(t.Context(), s, config.New().Snapshot()); err == nil || err.Error() != noActiveMedia {
			t.Fatal(err)
		}
	}
}

// TestProxyTracks 验证回答中的禁用段不会登记，双轨可用时在首帧前一次建齐。
func TestProxyTracks(t *testing.T) {
	cfg := LoadSettings(config.New().Snapshot())
	video := "m=video 9 UDP/TLS/RTP/SAVPF 116\r\na=rtpmap:116 H265/90000\r\na=sendonly\r\n"
	for _, direction := range []string{"inactive", "recvonly", "sendonly"} {
		answer := strings.Replace(testOfferAudio, "sendrecv", direction, 1) + video
		tracks, err := pullTracks(answer, cfg)
		if err != nil || tracks[media.CodecH265] == nil || (tracks[media.CodecG711A] != nil) != (direction == "sendonly") {
			t.Fatal(direction, tracks, err)
		}
	}
	if _, err := pullTracks(strings.Replace(testOfferAudio, "sendrecv", "inactive", 1), cfg); err == nil {
		t.Fatal("全部禁用的媒体段不能建立代理")
	}
}

// TestProxyAnswer 让双轨发布只被对端接受一个媒体段，检查未协商的轨道不会累计发送量。
func TestProxyAnswer(t *testing.T) {
	audio := &playTrack{codec: media.CodecG711U}
	video := &playTrack{codec: media.CodecH265}
	answer := testOfferAudio + "m=video 0 UDP/TLS/RTP/SAVPF 116\r\na=rtpmap:116 H265/90000\r\na=inactive\r\n"
	got, err := acceptedOutputs(answer, []*playTrack{audio, video})
	if err != nil || len(got) != 1 || got[0] != audio {
		t.Fatal(got, err)
	}
	for _, raw := range []string{strings.Replace(answer, "sendrecv", "sendonly", 1), strings.Replace(answer, "sendrecv", "inactive", 1)} {
		if _, err := acceptedOutputs(raw, []*playTrack{audio, video}); err == nil {
			t.Fatal("没有可接收的轨道却报告发布成功")
		}
	}
}

// TestProxyH264Profile 避免同一编码声明多种打包参数后，Pion 的实际发送负载号与接收计划不一致。
func TestProxyH264Profile(t *testing.T) {
	snap := config.New().Snapshot()
	p, err := clientPeer(t.Context(), snap)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	tr := &playTrack{codec: media.CodecH264, plan: sdp.Codec{Name: "H264", ClockRate: 90000, Fmtp: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}}
	if err = tr.bind(p.pc, 0, snap); err != nil {
		t.Fatal(err)
	}
	if err = tr.offerSourceCodec(p.pc); err != nil {
		t.Fatal(err)
	}
	offer, err := p.pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	desc, err := NormalizeOffer(offer.SDP)
	if err != nil {
		t.Fatal(err)
	}
	md := desc.MediaDescriptions[0]
	selected := pushTrack(desc, md, LoadSettings(snap))
	if !selected.active || selected.plan.Fmtp != tr.plan.Fmtp || len(md.MediaName.Formats) != 1 {
		t.Fatalf("负载号=%v，选中参数=%s，发送参数=%s", md.MediaName.Formats, selected.plan.Fmtp, tr.plan.Fmtp)
	}
}
