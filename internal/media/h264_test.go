package media

import (
	"encoding/hex"
	"math"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// videoGolden 是 media_avc、media_hevc 金样的公共结构。
type videoGolden struct {
	Cases []struct {
		Name  string `json:"name"`
		Input struct {
			SPSHex  string `json:"sps_hex"`
			VPSHex  string `json:"vps_hex"`
			PadLen  int    `json:"pad_len"`
			PadByte int    `json:"pad_byte"`
		} `json:"input"`
		Expect struct {
			OK         bool   `json:"ok"`
			Width      int    `json:"width"`
			Height     int    `json:"height"`
			FpsBitsHex string `json:"fps_bits_hex"`
		} `json:"expect"`
	} `json:"cases"`
	Probe    string `json:"probe"`
	Upstream string `json:"upstream"`
}

// fpsBitsHex 把 float32 的二进制表示写成 8 位小写十六进制，和探针输出格式一致。
func fpsBitsHex(f float32) string {
	var b [4]byte
	bits := math.Float32bits(f)
	b[0], b[1], b[2], b[3] = byte(bits>>24), byte(bits>>16), byte(bits>>8), byte(bits)
	return hex.EncodeToString(b[:])
}

// padded 按用例的补齐参数，用 b 把参数集补到总长度 total；total 不大于原长度时原样返回。
func padded(raw []byte, total, b int) []byte {
	if total <= len(raw) {
		return raw
	}
	out := make([]byte, total)
	copy(out, raw)
	for i := len(raw); i < total; i++ {
		out[i] = byte(b)
	}
	return out
}

// TestParseAVCInfoMatchesOfficial 把官方 getAVCInfo 的 1000 多个用例（合成边界、真实 x264 SPS、
// 截断、位翻转、随机串、1 MiB 补齐）全部回放，成功与否、宽高、帧率的二进制位都必须一致。
func TestParseAVCInfoMatchesOfficial(t *testing.T) {
	var g videoGolden
	if err := golden.Load("media_avc", &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 1000 {
		t.Fatalf("金样用例只有 %d 条", len(g.Cases))
	}
	okCount := 0
	for _, c := range g.Cases {
		sps, err := golden.Hex(c.Input.SPSHex)
		if err != nil {
			t.Fatal(err)
		}
		sps = padded(sps, c.Input.PadLen, c.Input.PadByte)
		info, ok := ParseAVCInfo(sps)
		if ok != c.Expect.OK || info.Width != c.Expect.Width || info.Height != c.Expect.Height ||
			fpsBitsHex(info.FPS) != c.Expect.FpsBitsHex {
			t.Errorf("%s: Go 版 ok=%v %dx%d fps=%s，官方 ok=%v %dx%d fps=%s", c.Name,
				ok, info.Width, info.Height, fpsBitsHex(info.FPS),
				c.Expect.OK, c.Expect.Width, c.Expect.Height, c.Expect.FpsBitsHex)
		}
		if ok {
			okCount++
		}
	}
	if okCount < 300 {
		t.Fatalf("成功用例只有 %d 条，语料覆盖不足", okCount)
	}
}

// TestParseAVCInfoNoPanic 任意字节输入都不能 panic，长度边界按官方判失败。
func TestParseAVCInfoNoPanic(t *testing.T) {
	for _, in := range [][]byte{nil, {}, {0x67}, {0x67, 0x64, 0x00}, {0x67, 0xff, 0xff, 0xff}, make([]byte, 1<<20+1)} {
		if _, ok := ParseAVCInfo(in); ok {
			t.Errorf("长度 %d 的输入不应成功", len(in))
		}
	}
}
