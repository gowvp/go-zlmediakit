package webrtc

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pion/sdp/v3"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestPublishOwnership 模拟两个同时协商成功的同名会话，只有一个能创建输出，退出后允许重推。
func TestPublishOwnership(t *testing.T) {
	m := &Manager{}
	req := PublishRequest{Info: media.MediaInfo{MediaTuple: media.MediaTuple{App: "live", Stream: "race"}}, Registry: media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfig{} })}
	var winners atomic.Int32
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			if m.claim(req) {
				winners.Add(1)
			}
		})
	}
	group.Wait()
	if got := winners.Load(); got != 1 {
		t.Fatal("同名流的写入者数量", got)
	}
	m.releasePush(req)
	if !m.claim(req) {
		t.Fatal("注销后没有释放写入权")
	}
	m.releasePush(req)
}

// TestPublisherRTSPMedia 验证协商后的媒体段：视频在前音频在后，编码和参数与应答一致，control 按启用段的序号编。
func TestPublisherRTSPMedia(t *testing.T) {
	offer := &sdp.SessionDescription{MediaDescriptions: []*sdp.MediaDescription{
		{MediaName: sdp.MediaName{Media: "audio"}},
		{MediaName: sdp.MediaName{Media: "video"}},
		{MediaName: sdp.MediaName{Media: "video"}},
	}}
	pub := &publisher{plans: []*playTrack{
		{active: true, codec: media.CodecOpus, plan: sdp.Codec{PayloadType: 111, Name: "opus", ClockRate: 48000, EncodingParameters: "2"}},
		{active: true, codec: media.CodecH264, plan: sdp.Codec{PayloadType: 106, Name: "H264", ClockRate: 90000}},
		{codec: media.CodecH264, plan: sdp.Codec{PayloadType: 107, Name: "H264", ClockRate: 90000}},
	}}
	want := "m=video 0 RTP/AVP 106\r\na=rtpmap:106 H264/90000\r\na=control:trackID=1\r\n" +
		"m=audio 0 RTP/AVP 111\r\na=rtpmap:111 opus/48000/2\r\na=control:trackID=0\r\n"
	if got := pub.rtspMedia(offer, Settings{}); got != want {
		t.Fatalf("媒体段不符：%q", got)
	}
	pub.rtspSDP = want
	if pub.RTSPMedia() != want {
		t.Fatal("RTSPMedia 没有返回协商结果")
	}
}

// TestPublisherRTSPMediaExtmapAndLast 媒体段带上和应答一致的 extmap（官方不支持的扩展、关闭 REMB 以外的 transport-cc 规则同应答）；
// 同类型有多个启用段时只保留最后一个，control 序号仍按启用段的序号；没有启用段时返回空串。
func TestPublisherRTSPMediaExtmapAndLast(t *testing.T) {
	ext := func(id, uri string) sdp.Attribute { return sdp.Attribute{Key: "extmap", Value: id + " " + uri} }
	md := func(kind string) *sdp.MediaDescription {
		return &sdp.MediaDescription{MediaName: sdp.MediaName{Media: kind}, Attributes: []sdp.Attribute{
			ext("1", "urn:ietf:params:rtp-hdrext:sdes:mid"),
			ext("2", "urn:3gpp:video-orientation"),
			ext("4", "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01"),
		}}
	}
	offer := &sdp.SessionDescription{MediaDescriptions: []*sdp.MediaDescription{md("video"), md("video"), md("audio")}}
	h264 := func(pt uint8) sdp.Codec { return sdp.Codec{PayloadType: pt, Name: "H264", ClockRate: 90000} }
	pub := &publisher{plans: []*playTrack{
		{active: true, codec: media.CodecH264, plan: h264(100)},
		{active: true, codec: media.CodecH264, plan: h264(101)},
		{active: true, codec: media.CodecOpus, plan: sdp.Codec{PayloadType: 111, Name: "opus", ClockRate: 48000, EncodingParameters: "2"}},
	}}
	want := "m=video 0 RTP/AVP 101\r\na=extmap:1 urn:ietf:params:rtp-hdrext:sdes:mid\r\n" +
		"a=extmap:4 http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01\r\n" +
		"a=rtpmap:101 H264/90000\r\na=control:trackID=1\r\n" +
		"m=audio 0 RTP/AVP 111\r\na=extmap:1 urn:ietf:params:rtp-hdrext:sdes:mid\r\n" +
		"a=extmap:4 http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01\r\n" +
		"a=rtpmap:111 opus/48000/2\r\na=control:trackID=2\r\n"
	if got := pub.rtspMedia(offer, Settings{}); got != want {
		t.Fatalf("媒体段不符：%q", got)
	}
	if got := pub.rtspMedia(offer, Settings{RembBitRate: 1}); strings.Contains(got, "transport-wide-cc") {
		t.Fatalf("开启 REMB 后不应公布 transport-cc：%q", got)
	}
	for _, tr := range pub.plans {
		tr.active = false
	}
	if got := pub.rtspMedia(offer, Settings{}); got != "" {
		t.Fatalf("没有启用段应返回空串：%q", got)
	}
}
