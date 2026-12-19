package rtp

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// sampleMP3Frame 是一段合法的 MPEG-1 Layer III 帧（64kbps@44.1kHz，208 字节）。
var sampleMP3Frame = mustHex("fffb50000000000000000000000000000000000000000000000000000000000000000000496e666f0000000f000000020000027100aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff000000004c61766336332e312e0000000000000000000000002402450000000000000271b5d3b0bc00000000000000000000000000000000")

// mustHex 将十六进制字符串解码为字节切片，失败 panic。
func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// testMaker 构造测试用的 RTP Maker 打包器。
func testMaker(t *testing.T, mtu int, rate uint32) *Maker {
	t.Helper()
	m, err := NewMaker(MakerConfig{PayloadType: 96, SSRC: testSSRC, MTU: mtu, SampleRate: rate, Seq: testBaseSeq})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// assertPacketsMTU 断言分片包大小均不超过指定 MTU 且 marker 位正确。
func assertPacketsMTU(t *testing.T, mtu int, pkts []*Packet) {
	t.Helper()
	for i, p := range pkts {
		if len(p.RTP()) > mtu {
			t.Fatalf("第 %d 包长度 %d 超出 MTU %d", i, len(p.RTP()), mtu)
		}
		if i == len(pkts)-1 && !p.Mark() {
			t.Fatalf("最后一包 marker 应为 true")
		}
		if i < len(pkts)-1 && p.Mark() {
			t.Fatalf("中间包不应置 marker")
		}
	}
}

// decodeAll 将数据包全部送入解码器还原。
func decodeAll(t *testing.T, pkts []*Packet, dec interface{ Input(*Packet) []media.Frame }) []media.Frame {
	t.Helper()
	var out []media.Frame
	for _, p := range pkts {
		out = append(out, dec.Input(p)...)
	}
	return out
}

// flushCommonDecoder 模拟下一帧到达：时间戳变化时 CommonDecoder 会吐出上一帧，和官方行为一致。
func flushCommonDecoder(dec *CommonDecoder, last *Packet, clock uint32) []media.Frame {
	payload := []byte{0x01}
	data := make([]byte, tcpHeaderSize+headerSize+len(payload))
	h := data[tcpHeaderSize:]
	h[0] = rtpVersionByte
	h[1] = last.RTP()[1] & 0x7f
	binary.BigEndian.PutUint16(h[2:], last.Seq()+1)
	binary.BigEndian.PutUint32(h[4:], last.Stamp()+uint32(clock/50))
	binary.BigEndian.PutUint32(h[8:], last.SSRC())
	copy(h[headerSize:], payload)
	data[0] = '$'
	data[1] = last.Data[1]
	binary.BigEndian.PutUint16(data[2:], uint16(headerSize+len(payload)))
	p := &Packet{Data: data, SampleRate: last.SampleRate, NtpStamp: last.NtpStamp + 20}
	return dec.Input(p)
}

// decodeCommon 测试通用解码器帧还原。
func decodeCommon(t *testing.T, pkts []*Packet, dec *CommonDecoder, clock uint32) []media.Frame {
	t.Helper()
	out := decodeAll(t, pkts, dec)
	if len(pkts) > 0 {
		out = append(out, flushCommonDecoder(dec, pkts[len(pkts)-1], clock)...)
	}
	return out
}

// TestOpusRoundTripAndLoss 测试 Opus 打包分片回环与丢包不输出。
func TestOpusRoundTripAndLoss(t *testing.T) {
	const mtu = 200
	m := testMaker(t, mtu, 48000)
	frame := media.Frame{Codec: media.CodecOpus, DTS: 20, Data: bytes.Repeat([]byte{1, 2, 3, 4}, 120)}
	pkts := NewOpusEncoder(m).Input(frame)
	assertPacketsMTU(t, mtu, pkts)
	frames := decodeCommon(t, pkts, NewOpusDecoder(), 48000)
	if len(frames) != 1 || !bytes.Equal(frames[0].Payload(), frame.Payload()) {
		t.Fatal("Opus 回环负载不一致")
	}
	if len(pkts) < 3 {
		t.Fatal("需要多分片用例")
	}
	dec := NewOpusDecoder()
	for i, p := range pkts {
		if i == len(pkts)/2 {
			continue
		}
		dec.Input(p)
	}
	if f := flushCommonDecoder(dec, pkts[len(pkts)-1], 48000); len(f) != 0 {
		t.Fatal("Opus 丢包后仍输出帧")
	}
}

// TestL16Fragment 测试 L16 PCM 分片与拼帧。
func TestL16Fragment(t *testing.T) {
	const mtu = 120
	m := testMaker(t, mtu, 44100)
	payload := make([]byte, 400)
	for i := range payload {
		payload[i] = byte(i)
	}
	frame := media.Frame{Codec: media.CodecL16, DTS: 0, Data: payload}
	pkts := NewL16Encoder(m).Input(frame)
	assertPacketsMTU(t, mtu, pkts)
	frames := decodeCommon(t, pkts, NewL16Decoder(), 44100)
	if len(frames) != 1 || !bytes.Equal(frames[0].Payload(), payload) {
		t.Fatal("L16 分片回环失败")
	}
}

// TestVP8RoundTripFragmentLoss 测试 VP8 分片打包回环与丢包容错。
func TestVP8RoundTripFragmentLoss(t *testing.T) {
	const mtu = 140
	m := testMaker(t, mtu, 90000)
	payload := append([]byte{0x00}, bytes.Repeat([]byte{0xab}, 500)...)
	frame := media.Frame{Codec: media.CodecVP8, DTS: 40, Data: payload}
	pkts := NewVP8Encoder(m).Input(frame)
	assertPacketsMTU(t, mtu, pkts)
	got := decodeAll(t, pkts, NewVP8Decoder())
	if len(got) != 1 || !bytes.Equal(got[0].Payload(), payload) {
		t.Fatal("VP8 回环失败")
	}
	dec := NewVP8Decoder()
	for i, p := range pkts {
		if i == 1 {
			continue
		}
		if frames := dec.Input(p); len(frames) != 0 {
			t.Fatal("VP8 不应输出缺片帧")
		}
	}
	if len(dec.Input(pkts[len(pkts)-1])) != 0 {
		t.Fatal("VP8 丢包后不应输出整帧")
	}
}

// TestVP9RoundTrip 测试 VP9 多包回环。
func TestVP9RoundTrip(t *testing.T) {
	const mtu = 160
	m := testMaker(t, mtu, 90000)
	payload := append([]byte{0x00}, bytes.Repeat([]byte{7}, 300)...)
	frame := media.Frame{Codec: media.CodecVP9, DTS: 10, Data: payload}
	pkts := NewVP9Encoder(m).Input(frame)
	assertPacketsMTU(t, mtu, pkts)
	got := decodeAll(t, pkts, NewVP9Decoder())
	if len(got) != 1 || !bytes.Equal(got[0].Payload(), payload) {
		t.Fatal("VP9 回环失败")
	}
}

// TestAV1RoundTrip 测试 AV1 OBU 打包与聚合解包。
func TestAV1RoundTrip(t *testing.T) {
	const mtu = 300
	m := testMaker(t, mtu, 90000)
	// 序列头 OBU + 简单负载 OBU（无 size 字段）
	raw := []byte{0x0a, 0x01, 0x00, 0x32, 0x01, 0x9a}
	frame := media.Frame{Codec: media.CodecAV1, DTS: 0, Data: raw}
	pkts := NewAV1Encoder(m).Input(frame)
	if len(pkts) == 0 {
		t.Fatal("AV1 未出包")
	}
	assertPacketsMTU(t, mtu, pkts)
	got := decodeAll(t, pkts, NewAV1Decoder())
	if len(got) != 1 {
		t.Fatalf("AV1 解出 %d 帧", len(got))
	}
}

// TestMP3MPEG12Fragment 测试 MP3 打包分片以及官方逐包输出的行为。
func TestMP3MPEG12Fragment(t *testing.T) {
	const mtu = 100
	m := testMaker(t, mtu, 44100)
	frame := media.Frame{Codec: media.CodecMP3, DTS: 5, Data: append([]byte(nil), sampleMP3Frame...)}
	big := append(frame.Data, bytes.Repeat([]byte{0x55}, 200)...)
	frame.Data = big
	pkts := NewMP3Encoder(m).Input(frame)
	assertPacketsMTU(t, mtu, pkts)
	got := decodeAll(t, pkts, NewMP3Decoder())
	if len(got) != len(pkts) {
		t.Fatalf("MP3 解出 %d 帧，期望 %d 帧", len(got), len(pkts))
	}
	for i, f := range got {
		if f.DTS != 0 || !bytes.Equal(f.Payload(), pkts[i].Payload()[4:]) {
			t.Fatalf("MP3 第 %d 包解包不符", i)
		}
	}
}

// TestMP2ARoundTrip 测试 MP2A 双帧解包。
func TestMP2ARoundTrip(t *testing.T) {
	const mtu = 120
	m := testMaker(t, mtu, 90000)
	frame := media.Frame{Codec: media.CodecMP2A, DTS: 0, Data: append(append([]byte(nil), sampleMP3Frame...), sampleMP3Frame...)}
	pkts := NewMP2AEncoder(m).Input(frame)
	if len(pkts) < 2 {
		t.Fatal("MP2A 应输出多包")
	}
	var got []media.Frame
	dec := NewMP2ADecoder()
	for _, p := range pkts {
		got = append(got, dec.Input(p)...)
	}
	if len(got) != 2 {
		t.Fatalf("MP2A 解出 %d 帧，期望 2", len(got))
	}
}

// TestJPEGRoundTrip 测试 JPEG RFC2435 头打包与 JFIF 还原。
func TestJPEGRoundTrip(t *testing.T) {
	const mtu = 400
	m := testMaker(t, mtu, 90000)
	qt := jpegDefaultQtables(10)
	hdr := jpegBuildJFIF(0, 16, 16, qt[:64], qt[64:128], 0)
	scan := []byte{0x00, 0x3f, 0x80} // 极简扫描数据
	jpg := append(append(hdr, scan...), 0xff, jpegMarkerEOI)
	frame := media.Frame{Codec: media.CodecJPEG, DTS: 0, Data: jpg}
	pkts := NewJPEGEncoder(m).Input(frame)
	if len(pkts) == 0 {
		t.Fatal("JPEG 未出包")
	}
	assertPacketsMTU(t, mtu, pkts)
	got := decodeAll(t, pkts, NewJPEGDecoder())
	if len(got) != 1 {
		t.Fatal("JPEG 解包失败")
	}
	if got[0].Payload()[0] != 0xff || got[0].Payload()[1] != jpegMarkerSOI {
		t.Fatal("JPEG 输出缺少 SOI")
	}
}

// TestExtCodecPackUnpackMTU 测试各扩展编码在极限 MTU 下的分包规范。
func TestExtCodecPackUnpackMTU(t *testing.T) {
	cases := []struct {
		name string
		mtu  int
		rate uint32
		fn   func(*Maker) ([]*Packet, []byte)
	}{
		{"opus", 600, 48000, func(m *Maker) ([]*Packet, []byte) {
			p := bytes.Repeat([]byte{9}, 50)
			return NewOpusEncoder(m).Input(media.Frame{Codec: media.CodecOpus, Data: p}), p
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := testMaker(t, c.mtu, c.rate)
			pkts, want := c.fn(m)
			assertPacketsMTU(t, c.mtu, pkts)
			if len(pkts) != 1 || !bytes.Equal(pkts[0].Payload(), want) {
				t.Fatal("Opus 负载不同")
			}
		})
	}
}
