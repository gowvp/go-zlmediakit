package rtmpmedia

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestOpusShortPackets 畸形短 Opus 包不产生帧，正常包仍能输出（对应 test_rtmp_audio_bounds testOpusShortPackets）。
// 允许超长：改写上游门禁需要遍历 1~4 字节增强短包与合法长包的完整组合断言。
func TestOpusShortPackets(t *testing.T) {
	t.Parallel()
	var sizes []int
	dec := newOpusDecoder(func(f media.Frame) error {
		sizes = append(sizes, len(f.Data))
		return nil
	}, nil)
	pkt := func(body []byte) *rtmp.Packet {
		return &rtmp.Packet{Type: rtmp.TypeAudio, Payload: body}
	}
	// 空包会让 data[0] 越界读；1~4 字节增强头包会把 size 下溢；AAC 单字节包在 *data 越界。
	if err := dec.Input(pkt(nil)); err != nil {
		t.Fatal(err)
	}
	for l := 1; l <= 4; l++ {
		p1 := make([]byte, l)
		for i := range p1 {
			p1[i] = 0x90
		}
		p2 := make([]byte, l)
		for i := range p2 {
			p2[i] = 0x91
		}
		if err := dec.Input(pkt(p1)); err != nil {
			t.Fatal(err)
		}
		if err := dec.Input(pkt(p2)); err != nil {
			t.Fatal(err)
		}
	}
	if err := dec.Input(pkt([]byte{0xA1})); err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 0 {
		t.Fatalf("畸形短包不应产生帧，得到 %d 帧", len(sizes))
	}
	if err := dec.Input(pkt(append([]byte{0x91}, append([]byte("Opus"), []byte("hello")...)...))); err != nil {
		t.Fatal(err)
	}
	if err := dec.Input(pkt(append([]byte{0xD0}, []byte("world")...))); err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 2 || sizes[0] != 5 || sizes[1] != 5 {
		t.Fatalf("正常 Opus 包长度 = %v，期望 [5 5]", sizes)
	}
}

// TestG711ShortPackets CommonRtmpDecoder 等价路径：至少 2 字节且去掉头后输出。
func TestG711ShortPackets(t *testing.T) {
	t.Parallel()
	var sizes []int
	dec, err := newG711Decoder(media.CodecG711A, func(f media.Frame) error {
		sizes = append(sizes, len(f.Data))
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	pkt := func(body []byte) *rtmp.Packet {
		return &rtmp.Packet{Type: rtmp.TypeAudio, Payload: body}
	}
	for _, body := range [][]byte{nil, {0x70}} {
		if err := dec.Input(pkt(body)); err != nil {
			t.Fatal(err)
		}
	}
	if len(sizes) != 0 {
		t.Fatalf("短包不应产生帧")
	}
	if err := dec.Input(pkt([]byte{0x70, 'a', 'b', 'c'})); err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 1 || sizes[0] != 3 {
		t.Fatalf("负载长度 = %d，期望 3", sizes[0])
	}
}

// TestPacketAccessorsEmpty 空包访问器返回安全值（对应 testRtmpPacketAccessors）。
func TestPacketAccessorsEmpty(t *testing.T) {
	t.Parallel()
	if rtmpAudioCodecID(nil) != 0 || rtmpAudioSampleRate(nil) != 0 || rtmpAudioSampleBit(nil) != 0 || rtmpAudioChannels(nil) != 0 {
		t.Fatal("空音频访问器应为零")
	}
	if isConfigPayload(rtmp.TypeAudio, nil) {
		t.Fatal("空音频包不是配置帧")
	}
	if parseVideoPayload(nil).codec != media.CodecInvalid {
		t.Fatal("空视频包没有编码号")
	}
	if isVideoKeyPayload(nil) || isConfigPayload(rtmp.TypeVideo, nil) {
		t.Fatal("空视频包不是关键帧，也不是配置帧")
	}
	oneAAC := []byte{0xAF}
	if isConfigPayload(rtmp.TypeAudio, oneAAC) {
		t.Fatal("1 字节 AAC 不是配置帧")
	}
	oneH264 := []byte{0x17}
	if !isVideoKeyPayload(oneH264) || isConfigPayload(rtmp.TypeVideo, oneH264) {
		t.Fatal("1 字节 H264 是关键帧头但不是配置帧")
	}
}

// TestOpusFourCCReject 非 Opus FourCC 的增强包必须丢弃。
func TestOpusFourCCReject(t *testing.T) {
	t.Parallel()
	var n int
	dec := newOpusDecoder(func(f media.Frame) error { n++; return nil }, nil)
	body := append([]byte{0x91}, append([]byte("AV01"), []byte("hello")...)...)
	if err := dec.Input(&rtmp.Packet{Type: rtmp.TypeAudio, Payload: body}); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("非 Opus FourCC 不应输出帧")
	}
	good := append([]byte{0x91}, append([]byte("Opus"), []byte("hello")...)...)
	if err := dec.Input(&rtmp.Packet{Type: rtmp.TypeAudio, Payload: good, Timestamp: 117}); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("匹配 FourCC 应输出一帧")
	}
}

// TestDemuxerEmptyAudio 零长音频包不应崩溃且后续合法包能正常建轨（对应 testDemuxerEmptyAudio）。
func TestDemuxerEmptyAudio(t *testing.T) {
	t.Parallel()
	demux := NewDemuxer(Config{}, nopSink{}, nil)
	if err := demux.InputRtmp(&rtmp.Packet{Type: rtmp.TypeAudio, Payload: nil}); err != nil {
		t.Fatal(err)
	}
	good := append([]byte{0xD0}, []byte("abc")...)
	if err := demux.InputRtmp(&rtmp.Packet{Type: rtmp.TypeAudio, Payload: good, Timestamp: 10}); err != nil {
		t.Fatal(err)
	}
	tracks := demux.Tracks()
	if len(tracks) != 1 {
		t.Fatalf("畸形包后合法包应建出 1 条音轨，实际得到 %d", len(tracks))
	}
}
