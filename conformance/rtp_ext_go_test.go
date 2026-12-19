package conformance

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// extCodecs 为每个用例创建独立的收发状态，避免不同轨道共用序号或缓冲。
func extCodecs(t *testing.T, s extSample) (func(*rtp.Packet) []media.Frame, func(media.Frame) []*rtp.Packet) {
	// 单轨时动态 PT 从 96 开始。JPEG 在 RFC 3551 静态表内，官方 SDP 和抓包都为 26。
	pt := uint8(96)
	if s.name == "jpeg" {
		pt = 26
	}
	m, err := rtp.NewMaker(rtp.MakerConfig{PayloadType: pt, SSRC: rtpDepSSRC, MTU: extMTU, SampleRate: s.clock})
	if err != nil {
		t.Fatal(err)
	}
	switch s.name {
	case "opus":
		return rtp.NewOpusDecoder().Input, rtp.NewOpusEncoder(m).Input
	case "l16":
		return rtp.NewL16Decoder().Input, rtp.NewL16Encoder(m).Input
	case "mp2":
		return rtp.NewMP2ADecoder().Input, rtp.NewMP2AEncoder(m).Input
	case "mp3":
		return rtp.NewMP3Decoder().Input, rtp.NewMP3Encoder(m).Input
	case "vp8":
		return rtp.NewVP8Decoder().Input, rtp.NewVP8Encoder(m).Input
	case "vp9":
		return rtp.NewVP9Decoder().Input, rtp.NewVP9Encoder(m).Input
	case "av1":
		return rtp.NewAV1Decoder().Input, rtp.NewAV1Encoder(m).Input
	case "jpeg":
		return rtp.NewJPEGDecoder().Input, rtp.NewJPEGEncoder(m).Input
	}
	t.Fatalf("没有 %s 的编解码器", s.name)
	return nil, nil
}

// replay 和官方版使用同一批原始输入。Go 端直接调用 RTP 编解码器，RTSP 服务端由 ZLM-31 负责。
func (s extSample) replay(t *testing.T, path, mode string) {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var g extCapture
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	payload := s.payload(t)
	if !slices.Equal(g.Input, s.inputs(payload, mode)) {
		t.Fatal("输入已变，请重新对照官方版")
	}
	if mode == "normal" {
		t.Run("raw", func(t *testing.T) { s.encodeRaw(t, g.Packets) })
	}
	if s.name == "av1" && mode != "malformed" && mode != "loss" {
		s.av1FrameTimes(t, g, payload)
	}
	sid := s.name == "vp9" && strings.HasPrefix(mode, "sid")
	if sid {
		extVP9Frames(t, g.Packets, payload[3:], mode)
	}
	s.replayPackets(t, g, payload, sid)
}

// av1FrameTimes 独立对照解包时间与官方各帧末包，避免编码时再次丢帧而掩盖误收。
func (s extSample) av1FrameTimes(t *testing.T, g extCapture, payload []byte) {
	t.Helper()
	var want, got []uint64
	for _, p := range g.Packets {
		if p.Marker {
			want = append(want, uint64(p.TSDiff)*1000/uint64(s.clock)+(extWarm+1)*40)
		}
	}
	d := rtp.NewAV1Decoder()
	for i, in := range append(s.warmup(payload), g.Input...) {
		pkt := s.packet(t, in)
		frames := d.Input(pkt)
		if hex.EncodeToString(pkt.Payload()) != in.Payload {
			t.Fatalf("第 %d 包被解包器改写", i)
		}
		if i < extWarm {
			continue
		}
		for _, f := range frames {
			got = append(got, f.DTS)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("Go 解包 DTS %v，官方帧末包对应 %v", got, want)
	}
}

// replayPackets 同时比较帧和包，检查兼容层没有改写共享的 VP9 输入。
func (s extSample) replayPackets(t *testing.T, g extCapture, payload []byte, sid bool) {
	decode, encode := extCodecs(t, s)
	// 和官方连接一样先送预热帧，保留 VP9 PictureID 和音频待输出的上一帧。
	var got []*rtp.Packet
	for i, in := range append(s.warmup(payload), g.Input...) {
		pkt := s.packet(t, in)
		frames := decode(pkt)
		if sid && hex.EncodeToString(pkt.Payload()) != in.Payload {
			t.Fatalf("第 %d 包的输入被解包器改写", i)
		}
		for _, frame := range frames {
			if sid && !bytes.Equal(frame.Payload(), payload[3:]) {
				t.Fatalf("第 %d 包解出的 VP9 帧与素材不同", i)
			}
			packets := encode(frame)
			if i >= extWarm {
				got = append(got, packets...)
			}
		}
	}
	extCompare(t, got, g.Packets)
}

// extVP9Frames 独立剥离官方输出的三字节描述符，以原始帧校验每个 marker 对应的内容。
func extVP9Frames(t *testing.T, packets []rtpCapPacket, source []byte, mode string) {
	t.Helper()
	var frame []byte
	var stamps []int64
	for i, p := range packets {
		payload, err := hex.DecodeString(p.Payload)
		if err != nil || len(payload) <= 3 || payload[0]&0x80 == 0 || payload[1]&0x80 == 0 {
			t.Fatalf("官方第 %d 包没有完整长帧号或帧体", i)
		}
		frame = append(frame, payload[3:]...)
		if p.Marker {
			if !bytes.Equal(frame, source) {
				t.Fatalf("官方第 %d 包结束的 VP9 帧与素材不同", i)
			}
			stamps = append(stamps, p.TSDiff)
			frame = frame[:0]
		}
	}
	want := []int64{0, 3600, 7200, 10800, 14400}
	if mode == "sidTruncated" {
		want = []int64{0, 3600, 10800, 14400}
	}
	if len(frame) != 0 || !slices.Equal(stamps, want) {
		t.Fatalf("官方帧末尾时间戳 %v，预期 %v，残余 %d 字节", stamps, want, len(frame))
	}
}

// packet 还原交织层交给解包器的包，按测试的固定帧间距换算毫秒时间。
func (s extSample) packet(t *testing.T, in rtpDepInput) *rtp.Packet {
	payload, err := hex.DecodeString(in.Payload)
	if err != nil {
		t.Fatal(err)
	}
	raw := rtpDepPacket(extPT, in, payload)
	if len(payload) == 0 {
		raw = extPadded(in)
	}
	return &rtp.Packet{Data: append(make([]byte, 4), raw...), SampleRate: s.clock, NtpStamp: uint64(in.TS) * 1000 / uint64(s.clock)}
}

// extCompare 完整比较包数、MTU、序号、时间戳、PT、marker 和负载，不忽略任何分片。
func extCompare(t *testing.T, got []*rtp.Packet, want []rtpCapPacket) {
	if len(got) != len(want) || len(want) == 0 {
		t.Fatalf("实际 %d 包，官方 %d 包", len(got), len(want))
	}
	for i, p := range got {
		h := p.RTP()
		if len(h) > extMTU || h[0] != 0x80 || p.SSRC() != rtpDepSSRC {
			t.Fatalf("包 %d 头或 MTU 不合规，长度 %d", i, len(h))
		}
		actual := rtpCapPacket{Marker: p.Mark(), PT: int(h[1] & 127), SeqDiff: int(p.Seq() - got[0].Seq()), TSDiff: int64(int32(p.Stamp() - got[0].Stamp())), Payload: hex.EncodeToString(p.Payload())}
		if actual != want[i] {
			t.Fatalf("第 %d 包实际 %+v，官方 %+v", i, actual, want[i])
		}
	}
}

// encodeRaw 直接从原素材提取首帧打包，防止编码器和解码器的错误互相抵消。
func (s extSample) encodeRaw(t *testing.T, want []rtpCapPacket) {
	ids := map[string]media.CodecID{
		"mp2": media.CodecMP2A, "mp3": media.CodecMP3, "opus": media.CodecOpus, "l16": media.CodecL16,
		"vp8": media.CodecVP8, "vp9": media.CodecVP9, "av1": media.CodecAV1, "jpeg": media.CodecJPEG,
	}
	data, err := os.ReadFile(filepath.Join(rtpCapMediaDir, "ext-"+s.file))
	if err != nil {
		t.Fatal(err)
	}
	switch s.name {
	case "mp2", "mp3":
		data = data[:384]
	case "opus":
		data = data[176:763]
	case "l16":
		data = data[:960]
	case "vp8", "vp9", "av1":
		data = data[44:]
	case "jpeg":
		// 将推送时的 Restart 间距直接写入样片，保留其原有量化表及扫描数据。
		data = append(append(append([]byte{}, data[:20]...), 0xff, 0xdd, 0, 4, 0, 64), data[20:]...)
	}
	_, encode := extCodecs(t, s)
	var got []*rtp.Packet
	for i := range extWarm + 5 {
		stamp := uint64((i + 1) * 40)
		// 官方 MP3 解包后每个片段独立交付且 DTS 始终为 0。
		if s.name == "mp3" {
			stamp = 0
		}
		packets := encode(media.Frame{Codec: ids[s.name], DTS: stamp, Data: data})
		if i >= extWarm {
			got = append(got, packets...)
		}
	}
	extCompare(t, got, want)
}
