package media

import (
	"errors"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// aacGolden 是 media_aac 金样的结构。op 有 parse、dump、make、frame_length 四种。
type aacGolden struct {
	Probe    string `json:"probe"`
	Upstream string `json:"upstream"`
	Cases    []struct {
		Name  string `json:"name"`
		Op    string `json:"op"`
		Input struct {
			CfgHex  string `json:"cfg_hex"`
			Length  int    `json:"length"`
			ADTSHex string `json:"adts_hex"`
			DataHex string `json:"data_hex"`
		} `json:"input"`
		Expect struct {
			Throws     bool   `json:"throws"`
			OK         bool   `json:"ok"`
			SampleRate int    `json:"sample_rate"`
			Channels   int    `json:"channels"`
			Ret        int    `json:"ret"`
			ADTSHex    string `json:"adts_hex"`
			CfgHex     string `json:"cfg_hex"`
			Len        int    `json:"len"`
		} `json:"expect"`
	} `json:"cases"`
}

// TestAACMatchesOfficial 把官方 AAC 配置函数的 1700 多个用例回放：
// 标准 ASC 全组合、越界取值、GASpecificConfig、PCE、SBR/PS、截断与位翻转、随机串、ADTS 头。
// 官方 assert 抛异常的用例，Go 版必须返回 ErrAACAssert。
func TestAACMatchesOfficial(t *testing.T) {
	var g aacGolden
	if err := golden.Load("media_aac", &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 1700 {
		t.Fatalf("金样用例只有 %d 条", len(g.Cases))
	}
	counts := map[string]int{}
	for _, c := range g.Cases {
		counts[c.Op]++
		switch c.Op {
		case "parse":
			checkAACParse(t, c.Name, c.Input.CfgHex, c.Expect.Throws, c.Expect.OK, c.Expect.SampleRate, c.Expect.Channels)
		case "dump":
			checkAACDump(t, c.Name, c.Input.CfgHex, c.Input.Length, c.Expect.Throws, c.Expect.Ret, c.Expect.ADTSHex)
		case "make":
			checkAACMake(t, c.Name, c.Input.ADTSHex, c.Expect.Throws, c.Expect.CfgHex)
		case "frame_length":
			data, err := golden.Hex(c.Input.DataHex)
			if err != nil {
				t.Fatal(err)
			}
			if got := AACFrameLength(data); got != c.Expect.Len {
				t.Errorf("%s: AACFrameLength = %d，官方 %d", c.Name, got, c.Expect.Len)
			}
		default:
			t.Fatalf("未知 op %q", c.Op)
		}
	}
	for _, op := range []string{"parse", "dump", "make", "frame_length"} {
		if counts[op] == 0 {
			t.Errorf("金样缺少 %s 用例", op)
		}
	}
}

// checkAACParse 校验 ParseAACConfig 与官方 parseAacConfig 一致。
func checkAACParse(t *testing.T, name, cfgHex string, throws, ok bool, rate, ch int) {
	t.Helper()
	cfg, err := golden.Hex(cfgHex)
	if err != nil {
		t.Fatal(err)
	}
	info, perr := ParseAACConfig(cfg)
	switch {
	case throws:
		if !errors.Is(perr, ErrAACAssert) {
			t.Errorf("%s: 官方断言失败，Go 版 err=%v info=%+v", name, perr, info)
		}
	case ok:
		if perr != nil || info.SampleRate != rate || info.Channels != ch {
			t.Errorf("%s: Go 版 %+v err=%v，官方 %d Hz %d 声道", name, info, perr, rate, ch)
		}
	default:
		if !errors.Is(perr, ErrAACConfig) {
			t.Errorf("%s: 官方返回失败，Go 版 err=%v info=%+v", name, perr, info)
		}
	}
}

// checkAACDump 校验 DumpAACConfig 与官方 dumpAacConfig 一致（ret>0 时逐字节比对 ADTS 头）。
func checkAACDump(t *testing.T, name, cfgHex string, length int, throws bool, ret int, adtsHex string) {
	t.Helper()
	cfg, err := golden.Hex(cfgHex)
	if err != nil {
		t.Fatal(err)
	}
	adts, derr := DumpAACConfig(cfg, length)
	switch {
	case throws:
		if !errors.Is(derr, ErrAACAssert) {
			t.Errorf("%s: 官方断言失败，Go 版 err=%v", name, derr)
		}
	case ret > 0:
		want, err := golden.Hex(adtsHex)
		if err != nil {
			t.Fatal(err)
		}
		if derr != nil || string(adts) != string(want) || len(adts) != ret {
			t.Errorf("%s: Go 版 %x err=%v，官方 %x", name, adts, derr, want)
		}
	default:
		if !errors.Is(derr, ErrAACConfig) {
			t.Errorf("%s: 官方返回 %d，Go 版 err=%v adts=%x", name, ret, derr, adts)
		}
	}
}

// checkAACMake 校验 MakeAACConfig 与官方 makeAacConfig 一致。
func checkAACMake(t *testing.T, name, adtsHex string, throws bool, cfgHex string) {
	t.Helper()
	adts, err := golden.Hex(adtsHex)
	if err != nil {
		t.Fatal(err)
	}
	cfg, merr := MakeAACConfig(adts)
	switch {
	case throws:
		if !errors.Is(merr, ErrAACAssert) {
			t.Errorf("%s: 官方断言失败，Go 版 err=%v cfg=%x", name, merr, cfg)
		}
	case cfgHex == "":
		if !errors.Is(merr, ErrAACConfig) {
			t.Errorf("%s: 官方返回空串，Go 版 err=%v cfg=%x", name, merr, cfg)
		}
	default:
		want, err := golden.Hex(cfgHex)
		if err != nil {
			t.Fatal(err)
		}
		if merr != nil || string(cfg) != string(want) {
			t.Errorf("%s: Go 版 %x err=%v，官方 %x", name, cfg, merr, want)
		}
	}
}

// TestDumpAACConfigNegativeLength 负数负载长度按无效处理，不 panic。
func TestDumpAACConfigNegativeLength(t *testing.T) {
	if _, err := DumpAACConfig([]byte{0x12, 0x10}, -1); !errors.Is(err, ErrAACConfig) {
		t.Fatalf("err = %v", err)
	}
}
