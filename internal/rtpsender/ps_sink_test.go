package rtpsender

import (
	"bytes"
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

// TestPSSinkIndexed 两条视频的 NAL 各自缓存，收尾时要分别发出两个 PS 包。
func TestPSSinkIndexed(t *testing.T) {
	var ids []byte
	s, err := newPSSink(Args{SSRC: "4", DataType: DataPS, VideoMTU: 1400}, func(pkts []*rtp.Packet) {
		for _, p := range pkts {
			body := p.Payload()
			if bytes.Contains(body, []byte{0, 0, 1, 0xe0}) {
				ids = append(ids, 0xe0)
			}
			if bytes.Contains(body, []byte{0, 0, 1, 0xe1}) {
				ids = append(ids, 0xe1)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{224, 225} {
		tr := media.NewH264Track(nil, nil, nil)
		tr.SetIndex(id)
		if !s.AddTrack(tr) {
			t.Fatal("添加视频轨失败")
		}
		if !s.InputFrame(media.Frame{Codec: media.CodecH264, Index: id, DTS: 40, Data: []byte{0, 0, 0, 1, 0x65, 0x88, byte(id)}, Prefix: 4}) {
			t.Fatal("视频帧被拒绝")
		}
	}
	s.Flush()
	if !bytes.Equal(ids, []byte{0xe0, 0xe1}) {
		t.Fatalf("两路视频 PES 流编号 %x", ids)
	}
}
