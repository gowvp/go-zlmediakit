package rtpsender

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestESSinkAAC 能把 AAC 帧打成 RTP。
func TestESSinkAAC(t *testing.T) {
	var n int
	sink, err := newESSink(Args{SSRC: "2", PayloadType: 96, OnlyAudio: true, AudioMTU: 600}, func(pkts []*rtp.Packet) {
		n += len(pkts)
	})
	if err != nil {
		t.Fatal(err)
	}
	tr, err := media.NewAACTrack([]byte{0x12, 0x10}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !sink.AddTrack(tr) {
		t.Fatal("加轨道失败")
	}
	data := make([]byte, 7+100)
	if !sink.InputFrame(media.Frame{Codec: media.CodecAAC, DTS: 20, Data: data, Prefix: 7}) {
		t.Fatal("输入失败")
	}
	if n == 0 {
		t.Fatal("应出包")
	}
}

// TestESSinkOnlyAudio 只发音频时忽略视频帧。
func TestESSinkOnlyAudio(t *testing.T) {
	sink, err := newESSink(Args{SSRC: "3", OnlyAudio: true, VideoMTU: 1400}, func([]*rtp.Packet) {})
	if err != nil {
		t.Fatal(err)
	}
	sink.AddTrack(media.NewH264Track(nil, nil, nil))
	payload := []byte{0, 0, 0, 1, 0x65}
	if sink.InputFrame(media.Frame{Codec: media.CodecH264, DTS: 1, Data: payload, Prefix: 4}) {
		t.Fatal("应忽略视频")
	}
}

// TestESSinkFlush 视频 Flush 应能调用到编码器。
func TestESSinkFlush(t *testing.T) {
	sink, err := newESSink(Args{SSRC: "4", VideoMTU: 1400, PayloadType: 96}, func([]*rtp.Packet) {})
	if err != nil {
		t.Fatal(err)
	}
	sink.AddTrack(media.NewH264Track(nil, nil, nil))
	sink.Flush()
	sink.AddTrackCompleted()
}

// TestESSinkTalkOpus 用话筒的静音包验证 Opus 音频确实经过外发管线，并按 48 kHz 计时。
func TestESSinkTalkOpus(t *testing.T) {
	var out []*rtp.Packet
	sink, err := newESSink(Args{SSRC: "130", PayloadType: 111, OnlyAudio: true, AudioMTU: 600, VideoMTU: 1400}, func(pkts []*rtp.Packet) {
		out = append(out, pkts...)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sink.AddTrack(media.NewOpusTrack(nil)) {
		t.Fatal("不能登记话筒音轨")
	}
	payload := []byte{0xf8, 0xff, 0xfe}
	for _, dts := range []uint64{20, 40} {
		if !sink.InputFrame(media.Frame{Codec: media.CodecOpus, DTS: dts, Data: payload}) {
			t.Fatal("话筒音频未送到设备")
		}
	}
	if len(out) != 2 || out[1].Stamp()-out[0].Stamp() != 960 || !bytes.Equal(out[0].Payload(), payload) {
		t.Fatal("回传包数量、时钟或内容异常")
	}
}
