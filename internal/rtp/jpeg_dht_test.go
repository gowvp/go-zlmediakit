package rtp

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// jpegProbeMTU 与官方编码器探针一致，首个分片还要装下双量化表和 Restart 头。
const jpegProbeMTU = 200

type jpegDHTCase struct {
	Name  string
	Input struct {
		Frame string `json:"frame_hex"`
	}
	Expect struct {
		Packets []string `json:"packets_hex"`
	}
}

// TestJPEGDHTGolden 用官方编码器的完整输入和输出对照，避免 RTP/JPEG 不传 DHT 造成漏测。
func TestJPEGDHTGolden(t *testing.T) {
	var g struct {
		Probe, Upstream string
		Cases           []jpegDHTCase
	}
	if err := golden.Load("rtp_jpeg", &g); err != nil {
		t.Fatal(err)
	}
	if g.Probe != "rtp/jpeg" || g.Upstream != "ZLMediaKit/ext-codec/JPEGRtp.cpp" || len(g.Cases) != 34 {
		t.Fatal("JPEG 探针用例不完整")
	}
	for _, c := range g.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			frame, err := golden.Hex(c.Input.Frame)
			if err != nil {
				t.Fatal(err)
			}
			c.check(t, frame)
		})
	}
}

// pixels 将可显示的输入与两张固定样片对照，区分标记变化和真实图像变化。
func (c jpegDHTCase) pixels(t *testing.T, frame []byte) []byte {
	t.Helper()
	if len(c.Expect.Packets) == 0 || c.Name == "missingSOF" {
		return nil
	}
	if c.Name == "dqtMarkerData" {
		// 改动了量化系数，只能和这张输入本身比较。
		return frame
	}
	path := "../../testdata/media/ext-jpeg.jpg"
	if strings.HasPrefix(c.Name, "restart4") {
		path = "../../testdata/media/ext-jpeg-restart.jpg"
	}
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	switch c.Name {
	case "original", "restart4":
		if !bytes.Equal(frame, source) {
			t.Fatal("探针原图与素材不一致")
		}
	case "noDHT", "recoverUnknown", "validThenUnknown":
		// 原图缺少标准表或额外携带未知表号，只校验从 RTP 重建的图像。
	default:
		extCompareJPEG(t, frame, source)
	}
	return source
}

// check 固定发送参数并校验每一包的完整字节，防止两侧能解码却遗漏 Restart 字段。
func (c jpegDHTCase) check(t *testing.T, frame []byte) {
	t.Helper()
	source := c.pixels(t, frame)
	m, err := NewMaker(MakerConfig{PayloadType: 26, SSRC: 1234, MTU: jpegProbeMTU, SampleRate: 90000})
	if err != nil {
		t.Fatal(err)
	}
	original := bytes.Clone(frame)
	got := NewJPEGEncoder(m).Input(media.Frame{Codec: media.CodecJPEG, DTS: 40, Data: frame})
	if !bytes.Equal(original, frame) {
		t.Fatal("编码器改写输入图片")
	}
	var want []*Packet
	for _, raw := range c.Expect.Packets {
		data, err := golden.Hex(raw)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, &Packet{Data: append(make([]byte, tcpHeaderSize), data...), NtpStamp: 40, SampleRate: 90000})
	}
	if len(want) > 0 {
		checkJPEGPackets(t, "官方", want, source)
	}
	if len(got) != len(want) {
		t.Fatalf("实际 %d 包，官方 %d 包", len(got), len(want))
	}
	for i, p := range got {
		if !bytes.Equal(p.RTP(), want[i].RTP()) {
			t.Fatalf("第 %d 包实际 %x，官方 %x", i, p.RTP(), want[i].RTP())
		}
	}
	if len(got) > 0 {
		checkJPEGPackets(t, "Go", got, source)
	}
}

// checkJPEGPackets 逐包检查分片边界，再验证整组只重建一帧且像素不变。
func checkJPEGPackets(t *testing.T, side string, packets []*Packet, source []byte) {
	t.Helper()
	for i, p := range packets {
		if len(p.RTP()) > jpegProbeMTU || p.Seq() != uint16(i) || p.Mark() != (i == len(packets)-1) {
			t.Fatalf("%s 分片 %d 的 MTU、序号或 marker 异常", side, i)
		}
	}
	frames := decodeAll(t, packets, NewJPEGDecoder())
	if len(frames) != 1 {
		t.Fatalf("%s 重建了 %d 帧", side, len(frames))
	}
	if source != nil {
		extCompareJPEG(t, frames[0].Payload(), source)
	}
}

// TestJPEGMarkerBounds 只在段首接受填充，截短、段长越界或缺少标记时拒绝整帧，下一帧仍能发送。
func TestJPEGMarkerBounds(t *testing.T) {
	source, err := os.ReadFile("../../testdata/media/ext-jpeg.jpg")
	if err != nil {
		t.Fatal(err)
	}
	for name, tail := range map[string][]byte{
		"onlyFF":      {0xff, 0xff, 0xff, 0xff, 0xff},
		"shortLength": {0xff, 0xff, 0xff, 0xdd, 0},
		"smallLength": {0xff, 0xff, 0xdd, 0, 1},
		"oversize":    {0xff, 0xff, 0xdd, 0xff, 0xff, 0, 0},
		"badDRI":      {0xff, 0xff, 0xdd, 0, 3, 0},
		"noMarker":    {0, 0xff, 0xdd, 0, 4, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// 保留原图前 107 字节和完整的正常后续段，防止解析器悄悄跳过坏段。
			bad := append(bytes.Clone(source[:107]), tail...)
			if name != "onlyFF" && name != "shortLength" {
				bad = append(bad, source[107:]...)
			}
			enc := NewJPEGEncoder(newTestMaker(t, 26, jpegProbeMTU, 90000))
			if got := enc.Input(media.Frame{Codec: media.CodecJPEG, Data: bad}); len(got) > 0 {
				t.Fatalf("坏段仍发送 %d 包", len(got))
			}
			if got := enc.Input(media.Frame{Codec: media.CodecJPEG, Data: source}); len(got) != 13 || got[0].Seq() != testBaseSeq {
				t.Fatal("坏段影响了后续帧或序号")
			}
		})
	}
}
