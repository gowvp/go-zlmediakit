package media

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// TestParseHEVCInfoMatchesOfficial 把官方 getHEVCInfo 的全部用例回放：合成的 VPS/SPS 边界、
// 真实 x265 码流、截断、位翻转、随机串；成功与否、宽高、帧率的二进制位都必须一致。
func TestParseHEVCInfoMatchesOfficial(t *testing.T) {
	var g videoGolden
	if err := golden.Load("media_hevc", &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 1500 {
		t.Fatalf("金样用例只有 %d 条", len(g.Cases))
	}
	okCount := 0
	for _, c := range g.Cases {
		vps, err := golden.Hex(c.Input.VPSHex)
		if err != nil {
			t.Fatal(err)
		}
		sps, err := golden.Hex(c.Input.SPSHex)
		if err != nil {
			t.Fatal(err)
		}
		info, ok := ParseHEVCInfo(vps, sps)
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
	if okCount < 700 {
		t.Fatalf("成功用例只有 %d 条，语料覆盖不足", okCount)
	}
}

// TestParseHEVCInfoNoPanic 短输入、空输入都不能 panic，SPS 不超过 2 字节一律失败。
func TestParseHEVCInfoNoPanic(t *testing.T) {
	for _, in := range [][]byte{nil, {}, {0x42}, {0x42, 0x01}, {0x42, 0x01, 0x01}, make([]byte, 1<<20+1)} {
		if _, ok := ParseHEVCInfo(in, in); ok {
			t.Errorf("长度 %d 的输入不应成功", len(in))
		}
	}
}
