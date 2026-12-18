package media

import (
	"fmt"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// stampGolden 是 media_stamp 金样的结构，op 有 stamp、delta、dts、ntp 四种。
type stampGolden struct {
	Probe    string      `json:"probe"`
	Upstream string      `json:"upstream"`
	Cases    []stampCase `json:"cases"`
}

type stampCase struct {
	Name  string `json:"name"`
	Op    string `json:"op"`
	Input struct {
		Ops []stampOp `json:"ops"`
		PTS []uint64  `json:"pts"`
	} `json:"input"`
	Expect struct {
		Outs      []stampOut `json:"outs"`
		Deltas    []int64    `json:"deltas"`
		Relatives []int64    `json:"relatives"`
		Rets      []bool     `json:"rets"`
		DTS       []uint64   `json:"dts"`
		Gets      []uint64   `json:"gets"`
	} `json:"expect"`
}

// stampOp 合并了四类输入操作的全部字段，用到哪个就读哪个。
type stampOp struct {
	Op       string `json:"op"`
	Who      int    `json:"who"`
	DTS      int64  `json:"dts"`
	PTS      int64  `json:"pts"`
	Playback int    `json:"playback"`
	Rollback any    `json:"rollback"`
	MaxDelta int64  `json:"max_delta"`
	Count    int    `json:"count"`
	Value    int64  `json:"value"`
	Stamp    int64  `json:"stamp"`
	RTP      uint32 `json:"rtp"`
	NtpMS    uint64 `json:"ntp_ms"`
	Rate     uint32 `json:"rate"`
}

type stampOut struct {
	DTS  int64 `json:"dts"`
	PTS  int64 `json:"pts"`
	Rel0 int64 `json:"rel0"`
	Rel1 int64 `json:"rel1"`
}

// rollbackFlag 把金样里 rollback 字段（stamp 用例是整数 -1/0/1，delta 用例是布尔）统一成 (值, 是否设置)。
func rollbackFlag(v any) (on, set bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case float64:
		return x > 0, x >= 0
	}
	return false, false
}

// rollbackOn 只取 rollback 字段的开关值，没设置时为假。
func rollbackOn(v any) bool {
	on, set := rollbackFlag(v)
	return on && set
}

// replayStamp 按金样里的操作驱动两个 Stamp，返回每个 revise 的输出。
func replayStamp(ops []stampOp) []stampOut {
	st := [2]*Stamp{NewStamp(), NewStamp()}
	var outs []stampOut
	for _, o := range ops {
		s := st[o.Who]
		switch o.Op {
		case "revise":
			d, p := s.Revise(o.DTS, o.PTS, false)
			outs = append(outs, stampOut{d, p, st[0].RelativeStampValue(), st[1].RelativeStampValue()})
		case "cfg":
			if o.Playback >= 0 {
				s.SetPlayback(o.Playback != 0)
			}
			if on, set := rollbackFlag(o.Rollback); set {
				s.EnableRollback(on)
			}
			if o.MaxDelta >= 0 {
				s.SetMaxDelta(o.MaxDelta)
			}
		case "sync":
			s.SyncTo(st[1-o.Who], o.Count)
		case "reset":
			s.Reset()
		case "set_rel":
			s.SetRelativeStamp(o.Value)
		}
	}
	return outs
}

// TestStampMatchesOfficial 用官方 Stamp 的探针金样逐值对照：正常、回环、回退、大幅跳变、B 帧、
// 音视频同步、回放、随机序列，以及 DeltaStamp、DtsGenerator、NtpStamp。
func TestStampMatchesOfficial(t *testing.T) {
	var g stampGolden
	if err := golden.Load("media_stamp", &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 60 {
		t.Fatalf("金样只有 %d 个用例", len(g.Cases))
	}
	for _, c := range g.Cases {
		t.Run(c.Name, func(t *testing.T) {
			switch c.Op {
			case "stamp":
				got := replayStamp(c.Input.Ops)
				if fmt.Sprint(got) != fmt.Sprint(c.Expect.Outs) {
					t.Errorf("输出不一致\n得到 %v\n官方 %v", got, c.Expect.Outs)
				}
			case "delta":
				replayDelta(t, c)
			case "dts":
				replayDts(t, c)
			case "ntp":
				replayNtp(t, c)
			default:
				t.Fatalf("未知 op %q", c.Op)
			}
		})
	}
}

// replayDelta 对照 DeltaStamp：Delta 返回值与 RelativeStamp 的累计值。
func replayDelta(t *testing.T, c stampCase) {
	d, d2 := NewDeltaStamp(), NewDeltaStamp()
	for i, o := range c.Input.Ops {
		on := rollbackOn(o.Rollback)
		if o.MaxDelta >= 0 {
			d.SetMaxDelta(o.MaxDelta)
			d2.SetMaxDelta(o.MaxDelta)
		}
		if got := d.Delta(o.Stamp, on); got != c.Expect.Deltas[i] {
			t.Errorf("第 %d 步 delta = %d，官方 %d", i, got, c.Expect.Deltas[i])
		}
		if got := d2.RelativeStamp(o.Stamp, on); got != c.Expect.Relatives[i] {
			t.Errorf("第 %d 步 relative = %d，官方 %d", i, got, c.Expect.Relatives[i])
		}
	}
}

// replayDts 对照 DtsGenerator 的返回值和 dts。
func replayDts(t *testing.T, c stampCase) {
	var g DtsGenerator
	for i, pts := range c.Input.PTS {
		dts, ok := g.Dts(pts)
		if ok != c.Expect.Rets[i] || dts != c.Expect.DTS[i] {
			t.Errorf("第 %d 步 pts=%d: (%d,%v)，官方 (%d,%v)", i, pts, dts, ok, c.Expect.DTS[i], c.Expect.Rets[i])
		}
	}
}

// replayNtp 对照 NtpStamp 的取值。
func replayNtp(t *testing.T, c stampCase) {
	var n NtpStamp
	k := 0
	for i, o := range c.Input.Ops {
		if o.Op == "set" {
			n.SetNtpStamp(o.RTP, o.NtpMS)
			continue
		}
		if got := n.NtpStamp(o.RTP, o.Rate); got != c.Expect.Gets[k] {
			t.Errorf("第 %d 步 rtp=%d: %d，官方 %d", i, o.RTP, got, c.Expect.Gets[k])
		}
		k++
	}
}
