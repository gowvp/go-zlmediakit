package rtp

import (
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// fixedClock 返回一个不走字的时钟，保证排序器里「等待超时」的路径在对照用例里不会触发。
func fixedClock() func() time.Time {
	t := time.Unix(1700000000, 0)
	return func() time.Time { return t }
}

// goldenFile 是探针金样的外层结构，用例的 input 和 expect 按各自的探针再解析。
type goldenFile struct {
	Probe    string       `json:"probe"`
	Upstream string       `json:"upstream"`
	Cases    []goldenCase `json:"cases"`
}

// goldenCase 是金样里的一个用例。
type goldenCase struct {
	Name   string          `json:"name"`
	Input  json.RawMessage `json:"input"`
	Expect json.RawMessage `json:"expect"`
}

// loadGolden 读取金样，缺失时测试失败并提示重录命令。
func loadGolden(t *testing.T, name string) goldenFile {
	t.Helper()
	var g goldenFile
	if err := golden.Load(name, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) == 0 {
		t.Fatalf("金样 %s 没有用例", name)
	}
	return g
}

// TestOracleSortor 把官方 PacketSortor 的 40 多组序列（乱序、重复、回环、大跳变、丢包、窗口参数）逐步对照：
// 每输入一个包后新输出的序号、抖动缓冲大小，以及全部输出，都要和官方版一致。
func TestOracleSortor(t *testing.T) {
	for _, c := range loadGolden(t, "rtp_sortor").Cases {
		t.Run(c.Name, func(t *testing.T) { runSortorCase(t, c) })
	}
}

// runSortorCase 回放一组排序器用例并和官方的每步结果对照。允许超长：输入解析、回放、逐步断言放在一起更容易对照金样。
func runSortorCase(t *testing.T, c goldenCase) {
	var in struct {
		Params []uint64 `json:"params"`
		Seqs   []int    `json:"seqs"`
	}
	var want struct {
		Outs   [][]uint16 `json:"outs"`
		Jitter []int      `json:"jitter"`
		All    []uint16   `json:"all"`
	}
	mustUnmarshal(t, c.Input, &in)
	mustUnmarshal(t, c.Expect, &want)

	var pending, all []uint16
	s := NewSortor(func(seq uint16, _ uint16) {
		pending = append(pending, seq)
		all = append(all, seq)
	}, fixedClock())
	if len(in.Params) == 3 {
		s.SetParams(in.Params[0], in.Params[1], in.Params[2])
	}
	for i, v := range in.Seqs {
		pending = nil
		switch v {
		case -1:
			s.Flush()
		case -2:
			s.Clear()
		default:
			s.Input(uint16(v), uint16(v))
		}
		if !reflect.DeepEqual(nonNil(pending), nonNil(want.Outs[i])) {
			t.Fatalf("第 %d 步（输入 %d）输出 %v，官方 %v", i, v, pending, want.Outs[i])
		}
		if s.JitterSize() != want.Jitter[i] {
			t.Fatalf("第 %d 步（输入 %d）抖动缓冲 %d，官方 %d", i, v, s.JitterSize(), want.Jitter[i])
		}
	}
	if !reflect.DeepEqual(nonNil(all), nonNil(want.All)) {
		t.Fatalf("全部输出不一致\n得到 %v\n官方 %v", all, want.All)
	}
}

// nonNil 把 nil 切片换成空切片，方便 DeepEqual。
func nonNil(s []uint16) []uint16 {
	if s == nil {
		return []uint16{}
	}
	return s
}

// mustUnmarshal 解析 JSON，失败时终止测试。
func mustUnmarshal(t *testing.T, raw json.RawMessage, v any) {
	t.Helper()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}

// trackStep 是 rtp_track 金样里每一步的期望。
type trackStep struct {
	Result string   `json:"result"`
	What   string   `json:"what"`
	Size   int      `json:"size"`
	Head   string   `json:"head"`
	Stamp  uint32   `json:"stamp"`
	Ntp    uint64   `json:"ntp"`
	Rate   uint32   `json:"rate"`
	Type   int      `json:"type"`
	Sorted []uint16 `json:"sorted"`
	SSRC   uint32   `json:"ssrc"`
	Jitter int      `json:"jitter"`
}

// trackOp 是 rtp_track 金样里的一个输入操作。
type trackOp struct {
	Op   string `json:"op"`
	Type int    `json:"type"`
	Rate int    `json:"rate"`
	Hex  string `json:"hex"`
	RTP  uint32 `json:"rtp"`
	MS   uint64 `json:"ms"`
	V    int    `json:"v"`
}

// TestOracleTrack 对照官方 RtpTrack::inputRtp：报文校验（长度、版本、CSRC、扩展、填充）、
// payload type 与 SSRC 锁定、交织前缀、NTP 时间戳、排序输出、抛异常还是静默丢弃。
func TestOracleTrack(t *testing.T) {
	for _, c := range loadGolden(t, "rtp_track").Cases {
		t.Run(c.Name, func(t *testing.T) {
			var in struct {
				Ops []trackOp `json:"ops"`
			}
			var want struct {
				Steps []trackStep `json:"steps"`
			}
			mustUnmarshal(t, c.Input, &in)
			mustUnmarshal(t, c.Expect, &want)

			var sorted []uint16
			tr := NewTrack(DefaultMaxSizeKB, fixedClock())
			tr.OnSorted = func(p *Packet) { sorted = append(sorted, p.Seq()) }
			for i, op := range in.Ops {
				sorted = nil
				got := runTrackOp(t, tr, op)
				w := want.Steps[i]
				if got.Result != w.Result {
					t.Fatalf("第 %d 步 %s：结果 %q，官方 %q（%s）", i, op.Op, got.Result, w.Result, got.What)
				}
				if w.Result == "throws" && got.What != w.What {
					t.Fatalf("第 %d 步：异常信息 %q，官方 %q", i, got.What, w.What)
				}
				if w.Result == "ok" && (got.Size != w.Size || got.Head != w.Head || got.Stamp != w.Stamp ||
					got.Ntp != w.Ntp || got.Rate != w.Rate || got.Type != w.Type) {
					t.Fatalf("第 %d 步：包 %+v，官方 %+v", i, got, w)
				}
				if !reflect.DeepEqual(nonNil(sorted), nonNil(w.Sorted)) {
					t.Fatalf("第 %d 步：排序输出 %v，官方 %v", i, sorted, w.Sorted)
				}
				if tr.SSRC() != w.SSRC || tr.Sortor().JitterSize() != w.Jitter {
					t.Fatalf("第 %d 步：ssrc=%d jitter=%d，官方 ssrc=%d jitter=%d", i, tr.SSRC(), tr.Sortor().JitterSize(), w.SSRC, w.Jitter)
				}
			}
		})
	}
}

// runTrackOp 执行一个操作，把 Input 的结果整理成 trackStep（其余字段由调用者比较）。
func runTrackOp(t *testing.T, tr *Track, op trackOp) trackStep {
	t.Helper()
	switch op.Op {
	case "ntp":
		tr.SetNtpStamp(op.RTP, op.MS)
	case "pt":
		tr.SetPayloadType(uint8(op.V))
	case "clear":
		tr.Clear()
	case "in":
		data, err := hex.DecodeString(op.Hex)
		if err != nil {
			t.Fatal(err)
		}
		p, err := tr.Input(media.TrackType(op.Type), op.Rate, data)
		switch {
		case err != nil:
			return trackStep{Result: "throws", What: err.Error()}
		case p == nil:
			return trackStep{Result: "null"}
		}
		return trackStep{
			Result: "ok", Size: len(p.Data), Head: hex.EncodeToString(p.Data[:4]),
			Stamp: p.Stamp(), Ntp: p.NtpStamp, Rate: p.SampleRate, Type: int(p.Type),
		}
	}
	return trackStep{}
}
