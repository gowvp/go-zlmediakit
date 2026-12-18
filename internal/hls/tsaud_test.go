package hls

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
)

// TestPutAUD_Opus Opus 帧没有控制头时补控制头：固定前缀加长度（每满 255 写一个 0xFF）；已经有的不重复补。
func TestPutAUD_Opus(t *testing.T) {
	cases := []struct {
		name    string
		payload []byte
		want    []byte
	}{
		{"短帧", make([]byte, 10), []byte{0x7F, 0xE0, 10}},
		{"刚好 255", make([]byte, 255), []byte{0x7F, 0xE0, 0xFF, 0}},
		{"长帧", make([]byte, 300), []byte{0x7F, 0xE0, 0xFF, 45}},
		{"过短不会被当成控制头", []byte{0x7F, 0xE0}, []byte{0x7F, 0xE0, 2}},
		{"已经带控制头", []byte{0x7F, 0xE0, 0x03, 1, 2, 3}, nil},
	}
	for _, c := range cases {
		buf := make([]byte, 16)
		n := putAUD(buf, media.CodecOpus, c.payload)
		if !bytes.Equal(buf[:n], c.want) {
			t.Errorf("%s：写入 %x，期望 %x", c.name, buf[:n], c.want)
		}
	}
}

// TestPutAUD_H266AndOthers H.266 缺少 AUD 时补；已有的不补；AAC 等其他编码什么也不写。
func TestPutAUD_H266AndOthers(t *testing.T) {
	buf := make([]byte, 16)
	if n := putAUD(buf, media.CodecH266, []byte{0, 0, 0, 1, 0x00, 0x79, 0x01}); !bytes.Equal(buf[:n], aud266) {
		t.Errorf("H.266 缺 AUD 应补：%x", buf[:n])
	}
	if n := putAUD(buf, media.CodecH266, []byte{0, 0, 0, 1, 0x00, 0xA1, 0x28, 0, 0, 0, 1}); n != 0 {
		t.Errorf("H.266 已有 AUD 不该再补：%d", n)
	}
	if n := putAUD(buf, media.CodecAAC, []byte{0xFF, 0xF1}); n != 0 {
		t.Errorf("AAC 不补任何东西：%d", n)
	}
}

// TestFindNALU 起始码（至少两个 0 加一个 1）后面至少还要有两个字节才算找到；找不到返回 -1。
func TestFindNALU(t *testing.T) {
	cases := []struct {
		in   []byte
		want int
	}{
		{[]byte{0, 0, 1, 0x65, 0x88}, 3},
		{[]byte{0, 0, 0, 1, 0x41, 0x9a}, 4},
		{[]byte{0, 0, 1, 0x65}, -1},
		{[]byte{0, 1, 0x65, 0x88}, -1},
		{[]byte{0x65, 0x88, 0x01}, -1},
		{nil, -1},
	}
	for _, c := range cases {
		if got := findNALU(c.in); got != c.want {
			t.Errorf("findNALU(%x) = %d，期望 %d", c.in, got, c.want)
		}
	}
}

// TestStartsWithNAL_SkipZero H.264 的写法：类型为 0 的 NAL 要跳过再看下一个；H.265 的写法不跳。
func TestStartsWithNAL_SkipZero(t *testing.T) {
	isAUD := func(p []byte) bool { return p[0]&0x1F == h264NALAUD }
	payload := []byte{0, 0, 0, 1, 0x00, 0x11, 0x22, 0, 0, 0, 1, 0x09, 0xF0}
	if !startsWithNAL(payload, isAUD, true) {
		t.Error("跳过类型 0 的 NAL 之后应找到 AUD")
	}
	if startsWithNAL(payload, isAUD, false) {
		t.Error("不跳过时第一个 NAL 类型是 0，不是 AUD")
	}
	if startsWithNAL([]byte{1, 2, 3}, isAUD, true) {
		t.Error("没有起始码不算")
	}
	buf := make([]byte, 16)
	if n := putAUD(buf, media.CodecH264, payload); n != 0 {
		t.Errorf("H.264 前导 NAL 类型为 0 但后面有 AUD，不该补：%d", n)
	}
}

// TestStreamTypeAndSid 各编码对应的 TS 流类型和 PES 流编号：视频 0xE0、音频 0xC0、其他私有流 0xBD；TS 不支持的编码流类型是 0。
func TestStreamTypeAndSid(t *testing.T) {
	cases := []struct {
		codec  media.CodecID
		stream uint8
		sid    uint8
	}{
		{media.CodecH264, mpegps.StreamH264, sidVideo},
		{media.CodecH265, mpegps.StreamH265, sidVideo},
		{media.CodecH266, mpegps.StreamH266, sidVideo},
		{media.CodecVP8, mpegps.StreamVP8, sidVideo},
		{media.CodecVP9, mpegps.StreamVP9, sidVideo},
		{media.CodecAV1, mpegps.StreamAV1, sidVideo},
		{media.CodecSVACV, mpegps.StreamSVACVideo, sidVideo},
		{media.CodecMP2V, mpegps.StreamMPEG2, sidVideo},
		{media.CodecAAC, mpegps.StreamAAC, sidAudio},
		{media.CodecG711A, mpegps.StreamG711A, sidAudio},
		{media.CodecG711U, mpegps.StreamG711U, sidAudio},
		{media.CodecG722, mpegps.StreamG722, sidAudio},
		{media.CodecG723, mpegps.StreamG723, sidAudio},
		{media.CodecG729, mpegps.StreamG729, sidAudio},
		{media.CodecOpus, mpegps.StreamOpus, sidAudio},
		{media.CodecMP3, mpegps.StreamMP3, sidAudio},
		{media.CodecSVACA, mpegps.StreamSVACAudio, sidAudio},
		{media.CodecMP2A, mpegps.StreamAudioMP1, sidAudio},
		{media.CodecJPEG, 0x21, sidPrivate1},
	}
	for _, c := range cases {
		if got := streamTypeOf(c.codec); got != c.stream {
			t.Errorf("编码 %v 的流类型 = %#x，期望 %#x", c.codec, got, c.stream)
		}
		if got := sidOfType(c.stream); got != c.sid {
			t.Errorf("流类型 %#x 的流编号 = %#x，期望 %#x", c.stream, got, c.sid)
		}
	}
	if streamTypeOf(media.CodecL16) != 0 || streamTypeOf(media.CodecInvalid) != 0 {
		t.Error("TS 不支持的编码流类型应为 0")
	}
}
