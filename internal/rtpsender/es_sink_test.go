package rtpsender

import (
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
