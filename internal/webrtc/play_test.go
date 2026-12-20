package webrtc

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/pion/sdp/v3"
)

// TestPlayPacketBatch 验证官方默认缓存同一时间戳的整帧，时间戳变化或达到上限才释放上一批。
func TestPlayPacketBatch(t *testing.T) {
	var tr playTrack
	first := &rtp.Packet{NtpStamp: 30}
	next := &rtp.Packet{NtpStamp: 50}
	if len(tr.batch(first)) != 0 || len(tr.batch(first)) != 0 {
		t.Fatal("同一帧不该分批")
	}
	if got := tr.batch(next); len(got) != 2 || got[0] != first || got[1] != first {
		t.Fatal("没有按顺序发出上一帧")
	}
	for i := 1; i < 1024; i++ {
		if len(tr.batch(next)) != 0 {
			t.Fatal("提前刷出")
		}
	}
	if len(tr.batch(next)) != 1024 {
		t.Fatal("未限制重复时间戳的缓存")
	}
}

// TestPlayLowLatency 低延迟模式关闭 RTP 合并，收到第一包就要发送。
func TestPlayLowLatency(t *testing.T) {
	tr := playTrack{immediate: true}
	pkt := &rtp.Packet{}
	if got := tr.batch(pkt); len(got) != 1 || got[0] != pkt {
		t.Fatal("低延迟模式不应等待下一帧")
	}
}

// TestPlayOtherClock 视频打包器需要下一帧才能输出首个关键帧。此前的缓存音频不属于这个 GOP。
func TestPlayOtherClock(t *testing.T) {
	tr := playTrack{codec: media.CodecOpus}
	config := media.Frame{Codec: media.CodecH264, Data: []byte{0x67, 0x42}}
	idr := media.Frame{Codec: media.CodecH264, Data: []byte{0x65, 0x80}}
	second := media.Frame{Codec: media.CodecH264, Data: []byte{0x41, 0x80}, PTS: 40}
	if tr.advance(config) || tr.advance(idr) || !tr.waitKey {
		t.Fatal("首个关键帧还没打包完成")
	}
	if tr.advance(second) || tr.waitKey {
		t.Fatal("首个关键帧打包完成后应接收音频")
	}
	if !tr.advance(media.Frame{Codec: media.CodecH264, Data: []byte{0x41, 0x80}, PTS: 80}) {
		t.Fatal("上一视频时间戳变化应当触发音频批次发送")
	}
}

// TestH265ProfileWithoutValue 检查没有携带 profile-id 的 H265 描述，官方会保留空参数名。
func TestH265ProfileWithoutValue(t *testing.T) {
	tr := playTrack{plan: sdp.Codec{Name: "H265", PayloadType: 116}}
	if got := tr.formatParams(&sdp.MediaDescription{}, Settings{}); got != "profile-id" {
		t.Fatalf("H265 参数为 %q", got)
	}
}

// TestPlayIndexed 两条相同编码的音轨只允许协商选中的一路进入打包器。
func TestPlayIndexed(t *testing.T) {
	var frames []int
	tr := playTrack{codec: media.CodecG711A, index: 193, encode: func(f media.Frame) []*rtp.Packet { frames = append(frames, f.Index); return nil }}
	for _, id := range []int{192, 193} {
		if err := tr.write(media.Frame{Codec: media.CodecG711A, Index: id}); err != nil {
			t.Fatal(err)
		}
	}
	if len(frames) != 1 || frames[0] != 193 {
		t.Fatalf("打包器收到 %v", frames)
	}
}
