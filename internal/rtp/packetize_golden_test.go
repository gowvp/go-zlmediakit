package rtp

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// goldenDir 是官方版抓包金样目录（相对本包目录），由 conformance 的 TestRTP_packetizeGolden 录制。
	goldenDir = "../../testdata/golden/rtp/packetize"
	// testSSRC 和 testBaseSeq 是重放时用的固定 SSRC 和起始序号。
	testSSRC    = 0x11223344
	testBaseSeq = 1000
	// testVideoMTU 和 testAudioMTU 是官方默认的 rtp.videoMtuSize、rtp.audioMtuSize。
	testVideoMTU = 1400
	testAudioMTU = 600
)

// goldenPacket 是金样里的一个 RTP 包（序号、时间戳相对本轨第一个保留包）。
type goldenPacket struct {
	Marker  bool   `json:"marker"`
	PT      int    `json:"pt"`
	SeqDiff int    `json:"seq_diff"`
	TSDiff  int64  `json:"ts_diff"`
	Payload string `json:"payload"`
}

// goldenCapture 是一个金样文件的内容。
type goldenCapture struct {
	SDP    string `json:"sdp"`
	Tracks []struct {
		Codec   string         `json:"codec"`
		FirstTS uint32         `json:"first_ts"`
		Packets []goldenPacket `json:"packets"`
	} `json:"tracks"`
}

// loadCapture 读取一个金样文件。
func loadCapture(t *testing.T, name string) goldenCapture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(goldenDir, name+".json"))
	if err != nil {
		t.Fatalf("读取金样失败: %v", err)
	}
	var g goldenCapture
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// goldenToPackets 把金样里的包还原成带 RTP 头的 Packet：序号从 testBaseSeq 起，
// 时间戳是首包时间戳加增量，NtpStamp 取时间戳换算成毫秒后向上取整
// （官方的 RTP 时间戳是毫秒向下取整换算来的，向上取整才能还原出原来的毫秒数）。
func goldenToPackets(t *testing.T, g goldenCapture, clock uint32) []*Packet {
	t.Helper()
	var out []*Packet
	for _, gp := range g.Tracks[0].Packets {
		payload, err := hex.DecodeString(gp.Payload)
		if err != nil {
			t.Fatal(err)
		}
		ts := uint32(int64(g.Tracks[0].FirstTS) + gp.TSDiff)
		data := make([]byte, tcpHeaderSize+headerSize+len(payload))
		h := data[tcpHeaderSize:]
		h[0] = rtpVersionByte
		h[1] = byte(gp.PT)
		if gp.Marker {
			h[1] |= markBit
		}
		binary.BigEndian.PutUint16(h[2:], uint16(testBaseSeq+gp.SeqDiff))
		binary.BigEndian.PutUint32(h[4:], ts)
		binary.BigEndian.PutUint32(h[8:], testSSRC)
		copy(h[headerSize:], payload)
		ms := (uint64(ts)*msPerSecond + uint64(clock) - 1) / uint64(clock)
		out = append(out, &Packet{Data: data, SampleRate: clock, NtpStamp: ms})
	}
	return out
}

// goldenEncoderCase 是按金样文件名推出的打包配置：官方默认配置加文件名里的变化。
type goldenEncoderCase struct {
	opt      VideoOptions
	videoMTU int
	audioMTU int
}

// caseFor 根据用例名返回配置，对应 conformance/rtp_packetize_test.go 里各用例的 [rtp] 覆盖。
func caseFor(name string) goldenEncoderCase {
	c := goldenEncoderCase{opt: VideoOptions{StapA: true}, videoMTU: testVideoMTU, audioMTU: testAudioMTU}
	switch {
	case strings.HasSuffix(name, "stap_a_off"):
		c.opt.StapA = false
	case strings.HasSuffix(name, "low_latency"):
		c.opt.LowLatency = true
	case strings.HasSuffix(name, "mtu600") && strings.HasPrefix(name, "h26"):
		c.videoMTU = 600
	case strings.HasSuffix(name, "mtu100"):
		c.audioMTU = 100
	}
	return c
}

// newTestMaker 创建重放用的 Maker。
func newTestMaker(t *testing.T, pt uint8, mtu int, clock uint32) *Maker {
	t.Helper()
	m, err := NewMaker(MakerConfig{PayloadType: pt, SSRC: testSSRC, MTU: mtu, SampleRate: clock, Seq: testBaseSeq})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// compareToGolden 逐包比较重新打出的包和金样：负载、marker、PT、序号增量、时间戳增量必须全部相同。
func compareToGolden(t *testing.T, g goldenCapture, got []*Packet) {
	t.Helper()
	want := g.Tracks[0].Packets
	if len(got) != len(want) {
		t.Fatalf("包数不同: 得到 %d，金样 %d", len(got), len(want))
	}
	for i, w := range want {
		p := got[i]
		gotTS := int64(int32(p.Stamp() - g.Tracks[0].FirstTS))
		switch {
		case hex.EncodeToString(p.Payload()) != w.Payload:
			t.Fatalf("第 %d 包负载不同:\n得到 %x\n金样 %s", i, p.Payload(), w.Payload)
		case p.Mark() != w.Marker:
			t.Fatalf("第 %d 包 marker 不同: 得到 %v，金样 %v", i, p.Mark(), w.Marker)
		case int(p.Seq()-testBaseSeq) != w.SeqDiff:
			t.Fatalf("第 %d 包序号增量不同: 得到 %d，金样 %d", i, p.Seq()-testBaseSeq, w.SeqDiff)
		case gotTS != w.TSDiff:
			t.Fatalf("第 %d 包时间戳增量不同: 得到 %d，金样 %d", i, gotTS, w.TSDiff)
		}
	}
}

// CheckVideoRoundTripGolden 把官方版的 H264、H265 包用本包的解包器还原成 NAL，再用打包器重新打包，
// 结果必须和官方版的包逐字节相同：这同时证明了解包和打包两个方向。
// 允许超长：表驱动覆盖多组视频编码在不同 MTU 下的往返解包再打包比对
func CheckVideoRoundTripGolden(t *testing.T, goldenClock func(string) uint32) {
	t.Helper()
	names := []string{
		"h264_small", "h264_large", "h264_slices", "h264_stap_a_off", "h264_mtu600", "h264_low_latency",
		"h265_small", "h265_large", "h265_mtu600",
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			g := loadCapture(t, name)
			clock := goldenClock(g.SDP)
			c := caseFor(name)
			var frames []media.Frame
			isH264 := strings.HasPrefix(name, "h264")
			dec264, dec265 := NewH264Decoder(), NewH265Decoder()
			for _, p := range goldenToPackets(t, g, clock) {
				var fs []media.Frame
				if isH264 {
					fs, _ = dec264.Input(p) // 尽力清理：本测试只需比对帧数据，不关心 gopStart
				} else {
					fs, _ = dec265.Input(p) // 尽力清理：本测试只需比对帧数据，不关心 gopStart
				}
				frames = append(frames, fs...)
			}
			m := newTestMaker(t, uint8(g.Tracks[0].Packets[0].PT), c.videoMTU, clock)
			var got []*Packet
			var flush func() []*Packet
			var input func(media.Frame) []*Packet
			if isH264 {
				e := NewH264Encoder(m, c.opt)
				input, flush = e.Input, e.Flush
			} else {
				e := NewH265Encoder(m, c.opt)
				input, flush = e.Input, e.Flush
			}
			for _, f := range frames {
				got = append(got, input(f)...)
			}
			got = append(got, flush()...)
			compareToGolden(t, g, got)
		})
	}
}

// CheckAudioRoundTripGolden 对 AAC 和 G.711 做同样的往返比对。G.711 的解包器要等到下一个时间戳才输出一帧，
// 所以最后一帧还没出来，打包结果比金样少一个包，只比较前面的部分。
func CheckAudioRoundTripGolden(t *testing.T, goldenClock func(string) uint32) {
	t.Helper()
	names := []string{"aac_8000", "aac_44100", "aac_48000", "aac_mtu100", "g711a", "g711u", "g711a_mtu100"}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			g := loadCapture(t, name)
			clock := goldenClock(g.SDP)
			c := caseFor(name)
			pkts := goldenToPackets(t, g, clock)
			var got []*Packet
			m := newTestMaker(t, uint8(g.Tracks[0].Packets[0].PT), c.audioMTU, clock)
			if strings.HasPrefix(name, "aac") {
				got = roundTripAAC(pkts, m)
			} else {
				got = roundTripG711(pkts, m, clock)
				g.Tracks[0].Packets = g.Tracks[0].Packets[:len(got)]
			}
			compareToGolden(t, g, got)
		})
	}
}

// roundTripAAC 把包解成 AAC 帧再重新打包。解包器给帧的 DTS 是上一个包的时间戳（官方版就是这样），
// 重新打包要用这个包自己的时间戳，所以这里把帧的 DTS 改成当前包的时间戳。
func roundTripAAC(pkts []*Packet, m *Maker) []*Packet {
	dec, enc := NewAACDecoder(), NewAACEncoder(m)
	var out []*Packet
	for _, p := range pkts {
		for _, f := range dec.Input(p) {
			f.DTS = p.NtpStamp
			out = append(out, enc.Input(f)...)
		}
	}
	return out
}

// roundTripG711 把包解成 G.711 帧再重新打包，编码时沿用重放用的 SDP 时钟频率。
func roundTripG711(pkts []*Packet, m *Maker, clock uint32) []*Packet {
	dec, enc := NewCommonDecoder(media.CodecG711A), NewG711Encoder(m, int(clock), 1, 16)
	var out []*Packet
	for _, p := range pkts {
		for _, f := range dec.Input(p) {
			out = append(out, enc.Input(f)...)
		}
	}
	return out
}

// TestG711LateJoin 从不足一包的位置接入，丢掉前一包跨两帧的残片后，边界必须与源从头打包一致。
func TestG711LateJoin(t *testing.T) {
	e := NewG711Encoder(newTestMaker(t, 8, 600, 8000), 8000, 1, 16)
	data := make([]byte, 480)
	for i := range data {
		data[i] = byte(i)
	}
	// 从第 32 字节接入，先收到不足以填完整 20 毫秒的一段。
	if got := e.Input(media.Frame{Codec: media.CodecG711A, DTS: 4, G711Offset: 32, Data: data[32:96]}); len(got) != 0 {
		t.Fatal("不完整的包不能输出")
	}
	got := e.Input(media.Frame{Codec: media.CodecG711A, DTS: 12, G711Offset: 96, Data: data[96:]})
	if len(got) != 2 {
		t.Fatalf("收到 %d 包，预期 2 包", len(got))
	}
	for i, p := range got {
		start := (i + 1) * 160
		if p.Stamp() != uint32(start) || !bytes.Equal(p.Payload(), data[start:start+160]) {
			t.Fatalf("第 %d 包时间戳 %d，预期从样本 %d 开始", i, p.Stamp(), start)
		}
	}
}
