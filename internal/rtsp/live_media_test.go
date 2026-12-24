package rtsp

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestMediaDescriptionCodecs 按官方实测核对参数集顺序、转义和 profile，缺项不能留下半个媒体段。
func TestMediaDescriptionCodecs(t *testing.T) {
	const vps = "QAEMAf//AWAAAAMAkAAAAwAAAwA8ugJA"
	const sps = "QgEBAWAAAAMAkAAAAwAAAwA8oAoIDxZbpKTC8BaAgAAAAwCAAAAMhA=="
	const pps = "RAHAc8GJ"
	var params [][]byte
	for _, text := range []string{vps, sps, pps} {
		b, err := base64.StdEncoding.DecodeString(text)
		if err != nil {
			t.Fatal(err)
		}
		params = append(params, b)
	}
	var b strings.Builder
	m := MediaDescription{}
	video := media.TrackInfo{CodecID: media.CodecH265}
	for i := range params {
		part := params[i]
		params[i] = nil
		if m.WriteMedia(&b, 0, video, 0, params) || b.Len() != 0 {
			t.Fatalf("缺少参数 %d 却生成了 SDP", i)
		}
		params[i] = part
	}
	if m.WriteMedia(&b, 0, media.TrackInfo{CodecID: media.CodecG711A, Channels: 1}, 0, nil) || b.Len() != 0 {
		t.Fatal("采样率为零却生成了 SDP")
	}
	want := "m=video 0 RTP/AVP 96\r\na=rtpmap:96 H265/90000\r\na=fmtp:96 level-id=60; profile-id=1; tier-flag=0; sprop-vps=" + vps + "; sprop-sps=" + sps + "; sprop-pps=" + pps + "\r\na=control:trackID=0\r\n"
	if !m.WriteMedia(&b, 0, video, 0, params) || b.String() != want {
		t.Fatalf("H.265 媒体段不符 %q", b.String())
	}
}

// TestPublishNativeBypass 验证主动推送原生 RTP 时可以直发，不能因为转协议打包器不支持该编码而拒绝。
func TestPublishNativeBypass(t *testing.T) {
	stream := publishStream{packets: new(ring.Subscriber[*rtp.Packet])}
	d := &SDPTrack{Type: media.TrackAudio, PT: 100, Codec: "opus", SampleRate: 48000, Channels: 2}
	if err := stream.setup(d, 2); err != nil {
		t.Fatal(err)
	}
	if ch := stream.channels[d.Type]; ch == nil || ch.channel != 2 || ch.encode != nil {
		t.Fatal("原生包的通道分配错误或发生了重复打包")
	}
}

// TestEncoderIndexed 验证 SDP 只声明第一条音频时，同编码的第二条不会混入 RTP 包。
func TestEncoderIndexed(t *testing.T) {
	desc := ParseSDP("v=0\r\nm=audio 0 RTP/AVP 8\r\na=control:trackID=0\r\n").AvailableTracks()[0]
	desc.sourceIndex = 192
	maker, err := rtp.NewMaker(rtp.MakerConfig{SSRC: 1, MTU: 1400, PayloadType: 8, SampleRate: 8000})
	if err != nil {
		t.Fatal(err)
	}
	encode, _, err := desc.NewEncoder(maker, rtp.VideoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{193, 192} {
		data := make([]byte, 1600)
		out := encode(media.Frame{Index: id, Codec: media.CodecG711A, Data: data})
		if (len(out) > 0) != (id == 192) {
			t.Fatalf("音轨 %d 输出了 %d 包", id, len(out))
		}
	}
}

// TestNewEncoderOpus 验证 SDP 声明 Opus 时能为它打出 RTP 包，WebRTC 推来的 Opus 才能被 RTSP 播放。
func TestNewEncoderOpus(t *testing.T) {
	desc := ParseSDP("v=0\r\nm=audio 0 RTP/AVP 111\r\na=rtpmap:111 opus/48000/2\r\na=control:trackID=0\r\n").AvailableTracks()[0]
	maker, err := rtp.NewMaker(rtp.MakerConfig{SSRC: 1, MTU: 1400, PayloadType: 111, SampleRate: 48000})
	if err != nil {
		t.Fatal(err)
	}
	encode, _, err := desc.NewEncoder(maker, rtp.VideoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out := encode(media.Frame{Codec: media.CodecOpus, Data: make([]byte, 120)})
	if len(out) != 1 || out[0].RTP()[1]&0x7f != 111 {
		t.Fatalf("Opus 打包结果不符 %d 包", len(out))
	}
	// 空帧不产生包，一个字节照常成包，超长帧按 MTU 拆成多个包，都不能 panic。
	for _, c := range []struct{ size, want int }{{0, 0}, {1, 1}, {5000, 4}} {
		if got := len(encode(media.Frame{Codec: media.CodecOpus, Data: make([]byte, c.size)})); got != c.want {
			t.Fatalf("%d 字节的 Opus 帧应得到 %d 包，实际 %d", c.size, c.want, got)
		}
	}
}

// TestWriteMediaOpus Opus 只写 rtpmap（opus/48000/2），没有 fmtp 行，负载类型和 control 序号沿用顺序规则；
// 采样率或声道不是 48000、2 时不宣告这条轨道。
func TestWriteMediaOpus(t *testing.T) {
	var b strings.Builder
	m := MediaDescription{}
	good := media.TrackInfo{CodecID: media.CodecOpus, SampleRate: 48000, Channels: 2}
	want := "m=audio 0 RTP/AVP 97\r\na=rtpmap:97 opus/48000/2\r\na=control:trackID=1\r\n"
	if !m.WriteMedia(&b, 1, good, 0, nil) || b.String() != want {
		t.Fatalf("Opus 媒体段不符 %q", b.String())
	}
	b.Reset()
	for _, bad := range []media.TrackInfo{{CodecID: media.CodecOpus, SampleRate: 16000, Channels: 2}, {CodecID: media.CodecOpus, SampleRate: 48000, Channels: 1}} {
		if m.WriteMedia(&b, 0, bad, 0, nil) || b.Len() != 0 {
			t.Fatalf("参数不是 48000/2 却生成了 SDP：%+v", bad)
		}
	}
}
