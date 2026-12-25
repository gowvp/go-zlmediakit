package webrtc

import (
	"bytes"
	"strings"
	"testing"

	pionrtp "github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtspserver"
)

// extPacket 组一个带两个头扩展的 RTP 包，返回序列化后的字节。
func extPacket(t *testing.T, profile uint16, csrc []uint32) []byte {
	t.Helper()
	h := pionrtp.Header{Version: 2, PayloadType: 96, SequenceNumber: 7, CSRC: csrc, Extension: true, ExtensionProfile: profile}
	for id, v := range map[uint8]string{3: "0", 5: "abc"} {
		if err := h.SetExtension(id, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := (&pionrtp.Packet{Header: h, Payload: []byte{1, 2, 3}}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestClearExtension 只清掉指定编号的扩展，包长、负载和其他扩展都不变；单字节、双字节两种格式和带 CSRC 的包都适用。
func TestClearExtension(t *testing.T) {
	for name, tc := range map[string]struct {
		profile uint16
		csrc    []uint32
	}{
		"单字节":    {pionrtp.ExtensionProfileOneByte, nil},
		"双字节":    {pionrtp.ExtensionProfileTwoByte, nil},
		"带 CSRC": {pionrtp.ExtensionProfileOneByte, []uint32{1, 2}},
	} {
		raw := extPacket(t, tc.profile, tc.csrc)
		size := len(raw)
		clearExtension(raw, 3)
		var p pionrtp.Packet
		if err := p.Unmarshal(raw); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if p.GetExtension(3) != nil || string(p.GetExtension(5)) != "abc" || !bytes.Equal(p.Payload, []byte{1, 2, 3}) || len(raw) != size {
			t.Errorf("%s: 清理后的包不对 %v", name, p)
		}
	}
}

// TestClearExtensionUntouched 编号为 0、包里没有这个扩展、没有扩展段、扩展类型未知、报文残缺时都不改动。
func TestClearExtensionUntouched(t *testing.T) {
	plain, err := (&pionrtp.Packet{Header: pionrtp.Header{Version: 2}, Payload: []byte{9}}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	unknown := extPacket(t, pionrtp.ExtensionProfileOneByte, nil)
	unknown[12], unknown[13] = 0x12, 0x34
	for name, tc := range map[string]struct {
		raw []byte
		id  uint8
	}{
		"编号为 0":  {extPacket(t, pionrtp.ExtensionProfileOneByte, nil), 0},
		"没有这个编号": {extPacket(t, pionrtp.ExtensionProfileOneByte, nil), 9},
		"没有扩展段":  {plain, 3},
		"未知类型":   {unknown, 3},
		"残缺":     {extPacket(t, pionrtp.ExtensionProfileOneByte, nil)[:14], 3},
		"空包":     {nil, 3},
	} {
		before := bytes.Clone(tc.raw)
		clearExtension(tc.raw, tc.id)
		if !bytes.Equal(before, tc.raw) {
			t.Errorf("%s: 包被改动", name)
		}
	}
}

// TestAnnouncedMids 同类型有多个启用段时取最后一个的编号，未启用的段不算。
func TestAnnouncedMids(t *testing.T) {
	md := func(kind, mid string) *sdp.MediaDescription {
		return &sdp.MediaDescription{MediaName: sdp.MediaName{Media: kind}, Attributes: []sdp.Attribute{{Key: "mid", Value: mid}}}
	}
	offer := &sdp.SessionDescription{MediaDescriptions: []*sdp.MediaDescription{md("video", "v"), md("audio", "a1"), md("audio", "a2"), md("audio", "a3")}}
	pub := &publisher{plans: []*playTrack{
		{active: true, codec: media.CodecH264}, {active: true, codec: media.CodecOpus}, {active: true, codec: media.CodecOpus}, {codec: media.CodecOpus},
	}}
	got := pub.announcedMids(offer)
	if len(got) != 2 || got[media.TrackVideo] != "v" || got[media.TrackAudio] != "a2" {
		t.Fatalf("公布的媒体段编号 = %v", got)
	}
}

// TestWriteRaw_KeyPromotionWhenMuxDisabled (B01) 覆盖：当转协议输出全部关闭且轨道已就绪时，
// 服务端不再解包，writeRaw 会把普通视频包提升为关键帧标记写入 raw 输出，对齐官方行为。
func TestWriteRaw_KeyPromotionWhenMuxDisabled(t *testing.T) {
	sdp := "v=0\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:trackID=0\r\n"
	raw, err := rtspserver.NewRawStream(media.MediaTuple{Vhost: "__defaultVhost__", App: "live", Stream: "test_key"}, false, sdp)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()

	mux := media.NewRegistry(nil).NewMuxer(media.MediaTuple{Vhost: "__defaultVhost__", App: "live", Stream: "test_key"}, media.ProtocolOption{}, nil, media.MuxerConfig{}, media.MuxerEvents{})
	mux.Sink().AddTrack(media.NewH264Track([]byte{0x67, 0x42, 0x00, 0x1f}, []byte{0x68, 0xce, 0x3c, 0x80}, nil))
	_, _ = mux.Sink().InputFrame(media.Frame{Codec: media.CodecH264, Data: []byte{0x65}}) // 尽力清理：提供有效帧数据
	_ = mux.Sink().AddTrackCompleted()                                                    // 尽力清理：标记齐全

	pub := &publisher{
		raw: raw,
		mux: mux,
	}

	_, sub := raw.Source.Attachment().(rtspPackets).SubscribePackets()
	defer sub.Close()

	pkt := rtp.NewPacket(media.TrackVideo, 90000, []byte{0x24, 0x00, 0x00, 0x0c, 0x80, 0x60, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00})
	pub.writeRaw(pkt, false)

	select {
	case item := <-sub.C():
		if !item.Key {
			t.Fatal("转协议关闭且轨道齐全时，视频包应当被提升为关键帧标记 (key=true)")
		}
	default:
		t.Fatal("未收到写入的 raw 包")
	}
}

// TestWriteRawPreservesNegotiatedSDP 确保直通描述只采用已协商参数：
// 收到带内参数集不能改变 DESCRIBE，客户端仍收到原始 RTP 数据。
// 允许超长：同一订阅验证前后 SDP 与原始 RTP 负载，避免拆开时丢失交互边界。
func TestWriteRawPreservesNegotiatedSDP(t *testing.T) {
	const fmtp = "a=fmtp:96 packetization-mode=1;profile-level-id=42e01f"
	sps := []byte{0x67, 0x42, 0x00, 0x1f}
	pps := []byte{0x68, 0xce, 0x3c, 0x80}
	idr := []byte{0x65, 0x80, 0x80}
	stapa := []byte{0x78, 0, 4, 0x67, 0x42, 0x00, 0x1f, 0, 4, 0x68, 0xce, 0x3c, 0x80, 0, 3, 0x65, 0x80, 0x80}
	for _, tc := range []struct {
		name, negotiatedSprop string
		payloads              [][]byte
	}{
		{"split", "", [][]byte{sps, pps, idr}},
		{"stap-a", "", [][]byte{stapa}},
		{"offer-sprop", ";sprop-parameter-sets=Z0LgHw==,aM4/gA==", [][]byte{sps, pps, idr}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sdp := "v=0\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\n" + fmtp + tc.negotiatedSprop + "\r\na=control:trackID=0\r\n"
			tuple := media.MediaTuple{Vhost: "__defaultVhost__", App: "live", Stream: "sdp_" + tc.name}
			raw, err := rtspserver.NewRawStream(tuple, false, sdp)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(raw.Close)
			mux := media.NewRegistry(nil).NewMuxer(tuple, media.ProtocolOption{}, nil, media.MuxerConfig{}, media.MuxerEvents{})
			pub := &publisher{raw: raw, mux: mux}
			attachment := raw.Source.Attachment()
			describe := attachment.(interface{ SDP() string })
			before := describe.SDP()
			if !strings.Contains(before, fmtp+tc.negotiatedSprop) || strings.Contains(before, "sprop-parameter-sets") != (tc.negotiatedSprop != "") {
				t.Fatalf("协商后的原始 fmtp 不符: %q", before)
			}
			_, sub := attachment.(rtspPackets).SubscribePackets()
			t.Cleanup(sub.Close)
			for i, payload := range tc.payloads {
				packet := &pionrtp.Packet{Header: pionrtp.Header{Version: 2, PayloadType: 96, SequenceNumber: uint16(i + 1), Marker: i == len(tc.payloads)-1}, Payload: payload}
				wire, err := packet.Marshal()
				if err != nil {
					t.Fatal(err)
				}
				pub.writeRaw(rtp.NewPacket(media.TrackVideo, 90000, wire), false)
			}
			if after := describe.SDP(); after != before {
				t.Errorf("带内参数集改写了已协商 SDP: before=%q after=%q", before, after)
			}
			for _, want := range tc.payloads {
				select {
				case item := <-sub.C():
					if got := rtpPayload(item.Data); !bytes.Equal(got, want) {
						t.Fatalf("直通 RTP 负载改变：got=%x want=%x", got, want)
					}
				default:
					t.Fatal("缺少原始 RTP 包")
				}
			}
		})
	}
}

// TestPlayer_AnnouncedMultiAudioFilter (B02) 覆盖：多音轨推流时，announced 必须严格过滤
// 仅允许 SDP 中最终公布的那一路 mid 写入 raw 直通，未公布的音频轨必须返回 false，防止双音轨交错。
func TestPlayer_AnnouncedMultiAudioFilter(t *testing.T) {
	pc, err := pion.NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()

	tr1, err := pc.AddTransceiverFromKind(pion.RTPCodecTypeAudio)
	if err != nil {
		t.Fatal(err)
	}
	tr2, err := pc.AddTransceiverFromKind(pion.RTPCodecTypeAudio)
	if err != nil {
		t.Fatal(err)
	}

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}

	p := &player{
		pc: pc,
		push: &publisher{
			rawMids: map[media.TrackType]string{
				media.TrackAudio: tr2.Mid(),
			},
		},
	}

	if p.announced(tr1.Receiver(), media.TrackAudio) {
		t.Fatal("未公布的音频轨 tr1 不应被 announced 放行")
	}
	if !p.announced(tr2.Receiver(), media.TrackAudio) {
		t.Fatal("已公布的音频轨 tr2 必须被 announced 放行")
	}
}
