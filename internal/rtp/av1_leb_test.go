package rtp

import (
	"bytes"
	"encoding/hex"
	"os"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// TestAV1LEBLimits 按位保留原始值，既允许非最短编码，也不能吞掉长度后的第一个载荷字节。
func TestAV1LEBLimits(t *testing.T) {
	for _, c := range []struct {
		name, input string
		value       uint64
		size        int
	}{
		{"empty", "", 0, 0},
		{"truncated", "80", 0, 0},
		{"truncated8", "8080808080808080", 0, 0},
		{"nine", "8a8080808080808000", 0, 0},
		{"ten", "8a808080808080808000", 0, 0},
		{"zero", "0080", 0, 1},
		{"high", "8001aa", 128, 2},
		{"seven", "8a808080808000aa", 10, 7},
		{"eight", "8a80808080808000aa", 10, 8},
		{"max", "ffffffffffffff7faa", 1<<56 - 1, 8},
	} {
		t.Run(c.name, func(t *testing.T) {
			data, err := hex.DecodeString(c.input)
			if err != nil {
				t.Fatal(err)
			}
			v, n, ok := readLeb128(data)
			if ok != (c.size > 0) || n != c.size || v != c.value {
				t.Fatalf("LEB128 %x 实际值 %d，长度 %d，成功 %t", data, v, n, ok)
			}
		})
	}
}

type av1LEBCase struct {
	Name  string
	Input struct {
		Frame string `json:"frame_hex"`
		Next  string `json:"next_hex"`
	}
	Expect struct {
		Packets []string `json:"packets_hex"`
		Next    []string `json:"next_packets_hex"`
	}
}

// TestAV1LEBGolden 独立直喂原始帧，避免解包器先过滤超长字段，让打包器的错误漏过。
func TestAV1LEBGolden(t *testing.T) {
	var g struct {
		Probe, Upstream string
		Cases           []av1LEBCase
	}
	if err := golden.Load("rtp_av1", &g); err != nil {
		t.Fatal(err)
	}
	if g.Probe != "rtp/av1" || g.Upstream != "ZLMediaKit/ext-codec/AV1Rtp.cpp" || len(g.Cases) != 8 {
		t.Fatal("AV1 原帧探针用例不完整")
	}
	sample, err := os.ReadFile("../../testdata/media/ext-libaom-av1.ivf")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range g.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			// 跳过 IVF 文件头和首帧的容器头，下一帧使用完整原始样片。
			if len(sample) <= 44 || c.Input.Next != hex.EncodeToString(sample[44:]) || len(c.Expect.Next) != 3 {
				t.Fatal("恢复帧与原始素材或预期包数不同")
			}
			m, err := NewMaker(MakerConfig{PayloadType: 96, SSRC: 1234, MTU: 200, SampleRate: 90000})
			if err != nil {
				t.Fatal(err)
			}
			enc := NewAV1Encoder(m)
			checkAV1Raw(t, enc, c.Input.Frame, 40, c.Expect.Packets)
			checkAV1Raw(t, enc, c.Input.Next, 80, c.Expect.Next)
		})
	}
}

// checkAV1Raw 比较所有带头报文，连续使用同一编码器，检查拒绝的输入是否消耗了序号。
func checkAV1Raw(t *testing.T, enc *AV1Encoder, raw string, stamp uint64, want []string) {
	t.Helper()
	in, err := golden.Hex(raw)
	if err != nil {
		t.Fatal(err)
	}
	before := bytes.Clone(in)
	packets := enc.Input(media.Frame{Codec: media.CodecAV1, DTS: stamp, Data: in})
	if !bytes.Equal(in, before) {
		t.Fatal("编码器改写了输入帧")
	}
	if len(packets) != len(want) {
		t.Errorf("时刻 %d 实际 %d 包，官方 %d 包", stamp, len(packets), len(want))
		return
	}
	for i, p := range packets {
		if got := hex.EncodeToString(p.RTP()); got != want[i] {
			t.Fatalf("时刻 %d 第 %d 包为 %s，官方 %s", stamp, i, got, want[i])
		}
	}
}
