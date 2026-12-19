package rtpsender

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestPSSinkFrames 有 H264 轨道时能把帧打成 RTP。
func TestPSSinkFrames(t *testing.T) {
	var n int
	sink, err := newPSSink(Args{SSRC: "1", PayloadType: 96, VideoMTU: 1400, DataType: DataPS}, func(pkts []*rtp.Packet) {
		n += len(pkts)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sink.AddTrack(media.NewH264Track([]byte{0x67, 1}, []byte{0x68, 1}, nil)) {
		t.Fatal("加轨道失败")
	}
	sink.AddTrackCompleted()
	payload := []byte{0, 0, 0, 1, 0x65, 0x88, 0, 0x80}
	if !sink.InputFrame(media.Frame{Codec: media.CodecH264, DTS: 40, PTS: 40, Data: payload, Prefix: 4}) {
		t.Fatal("输入帧失败")
	}
	sink.Flush()
	if n == 0 {
		t.Fatal("应产出 RTP")
	}
	sink.AddTrackCompleted()
}

// TestPSSinkH265 PS 模式支持 H265 轨。
func TestPSSinkH265(t *testing.T) {
	sink, err := newPSSink(Args{SSRC: "2", DataType: DataTS, VideoMTU: 1500}, func([]*rtp.Packet) {})
	if err != nil {
		t.Fatal(err)
	}
	if !sink.AddTrack(media.NewH265Track(nil, nil, nil, nil)) {
		t.Fatal("应接受 H265")
	}
}

// TestPSSinkNoTrack 未登记轨道时不应处理帧。
func TestPSSinkNoTrack(t *testing.T) {
	sink, err := newPSSink(Args{SSRC: "1", DataType: DataPS, VideoMTU: 1400}, func([]*rtp.Packet) {})
	if err != nil {
		t.Fatal(err)
	}
	if sink.InputFrame(media.Frame{Codec: media.CodecG711A, DTS: 0, Data: make([]byte, 10)}) {
		t.Fatal("无轨道不应处理")
	}
}

// TestAlignTSMTU TS 封装时 MTU 应对齐 188 倍数负载。
func TestAlignTSMTU(t *testing.T) {
	if got := alignTSMTU(1500); got > 1500 || got < 12 {
		t.Fatalf("对齐结果异常 %d", got)
	}
}
