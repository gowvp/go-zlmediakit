package mpegps

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// errnoAssert 是金样里 -999 的含义：上游 assert 失败（被官方版捕获后丢弃这一块数据）。
const errnoAssert = -999

// psGolden 是 mpeg_ps 金样的结构。op 有 demux 和 mux 两种。
type psGolden struct {
	Probe    string   `json:"probe"`
	Upstream string   `json:"upstream"`
	Cases    []psCase `json:"cases"`
}

type psCase struct {
	Name    string `json:"name"`
	Op      string `json:"op"`
	Crashed bool   `json:"crashed"`
	Input   struct {
		StreamHex string    `json:"stream_hex"`
		Chunk     int       `json:"chunk"`
		Codecs    []int     `json:"codecs"`
		Frames    []psFrame `json:"frames"`
	} `json:"input"`
	Expect struct {
		Rets   []int     `json:"rets"`
		Events []psEvent `json:"events"`
		Sids   []int     `json:"sids"`
		Frames []psOut   `json:"frames"`
	} `json:"expect"`
}

type psFrame struct {
	Index   int    `json:"index"`
	Flags   int    `json:"flags"`
	PTS     int64  `json:"pts"`
	DTS     int64  `json:"dts"`
	DataHex string `json:"data_hex"`
	DataLen int    `json:"data_len"`
	Fill    int    `json:"fill"`
}

type psEvent struct {
	Kind    string `json:"kind"`
	Stream  int    `json:"stream"`
	CodecID int    `json:"codecid"`
	Finish  int    `json:"finish"`
	Flags   int    `json:"flags"`
	PTS     int64  `json:"pts"`
	DTS     int64  `json:"dts"`
	Size    int    `json:"size"`
	FNV     string `json:"fnv"`
	HeadHex string `json:"head_hex"`
}

type psOut struct {
	Ret     int    `json:"ret"`
	OutLen  int    `json:"out_len"`
	FNV     string `json:"fnv"`
	HeadHex string `json:"head_hex"`
	OutHex  string `json:"out_hex"`
}

// fnvHex 与探针一致：FNV-1a 64 位，十六进制补零到 16 位。
func fnvHex(b []byte) string {
	h := uint64(1469598103934665603)
	for _, c := range b {
		h ^= uint64(c)
		h *= 1099511628211
	}
	return fmt.Sprintf("%016x", h)
}

// retCode 把 Input 的结果换算成金样里的整数：成功是消耗的字节数，失败是 -errno，断言失败是 -999。
func retCode(n int, err error) int {
	switch {
	case err == nil:
		return n
	case errors.Is(err, ErrAssert):
		return errnoAssert
	case errors.Is(err, ErrTooBig):
		return -7
	case errors.Is(err, ErrInvalid):
		return -22
	}
	return -1000
}

// replayDemux 用金样里的输入和切块方式驱动 Demuxer，返回每次 Input 的返回值和事件序列。
func replayDemux(stream []byte, chunk int) ([]int, []psEvent) {
	var events []psEvent
	d := NewDemuxer(func(p Packet) {
		head := p.Data
		if len(head) > 32 {
			head = head[:32]
		}
		events = append(events, psEvent{
			Kind: "packet", Stream: p.Stream, CodecID: p.CodecID, Flags: p.Flags,
			PTS: p.PTS, DTS: p.DTS, Size: len(p.Data), FNV: fnvHex(p.Data), HeadHex: hex.EncodeToString(head),
		})
	}, func(s StreamInfo) {
		fin := 0
		if s.Finish {
			fin = 1
		}
		events = append(events, psEvent{Kind: "stream", Stream: s.Stream, CodecID: s.CodecID, Finish: fin})
	})
	step := chunk
	if step == 0 {
		step = len(stream)
	}
	if len(stream) == 0 {
		step = 1
	}
	rets := []int{}
	for i := 0; i < len(stream); i += step {
		end := min(i+step, len(stream))
		rets = append(rets, retCode(d.Input(stream[i:end])))
	}
	return rets, events
}

// TestDemuxMatchesOfficial 把官方 libmpeg 解复用器的全部探针用例回放：标准流、各种切块、
// MPEG-1、三个兼容宏、PSM 变化、各种畸形输入和 200 条固定种子的随机变异。
// 官方子进程崩溃的用例（crashed）没有定义行为，跳过。
func TestDemuxMatchesOfficial(t *testing.T) {
	var g psGolden
	if err := golden.Load("mpeg_ps", &g); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, c := range g.Cases {
		if c.Op != "demux" || c.Crashed {
			continue
		}
		count++
		stream, err := hex.DecodeString(c.Input.StreamHex)
		if err != nil {
			t.Fatal(err)
		}
		rets, events := replayDemux(stream, c.Input.Chunk)
		if !equalInts(rets, c.Expect.Rets) {
			t.Errorf("%s: 返回值 = %v，官方 %v", c.Name, rets, c.Expect.Rets)
			continue
		}
		if msg := diffEvents(events, c.Expect.Events); msg != "" {
			t.Errorf("%s: %s", c.Name, msg)
		}
	}
	if count < 200 {
		t.Fatalf("回放的解复用用例只有 %d 条", count)
	}
}

// equalInts 比较两个整数切片（nil 与空切片视为相等）。
func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// diffEvents 逐条比较事件序列，不同时返回说明文字。
func diffEvents(got, want []psEvent) string {
	var sb strings.Builder
	if len(got) != len(want) {
		fmt.Fprintf(&sb, "事件数 %d，官方 %d；", len(got), len(want))
	}
	for i := 0; i < min(len(got), len(want)); i++ {
		if got[i] != want[i] {
			fmt.Fprintf(&sb, "第 %d 条事件 %+v，官方 %+v；", i, got[i], want[i])
			break
		}
	}
	return sb.String()
}

// replayMux 按金样输入驱动 Muxer，返回每次添加流的返回值和每帧的输出。
// 允许超长：一条线从添加流、构造数据到换算输出，拆开后需要来回传很多中间值。
func replayMux(codecs []int, frames []psFrame) ([]int, []psOut, error) {
	m := NewMuxer()
	var sids []int
	for _, c := range codecs {
		sid, err := m.AddStream(c)
		if err != nil {
			sid = errnoAssert
		}
		sids = append(sids, sid)
	}
	var outs []psOut
	for _, f := range frames {
		var data []byte
		if f.DataLen > 0 {
			data = make([]byte, f.DataLen)
			for i := range data {
				data[i] = byte(f.Fill)
			}
		} else {
			var err error
			if data, err = hex.DecodeString(f.DataHex); err != nil {
				return nil, nil, err
			}
		}
		sid := 0x7F
		if f.Index >= 0 && f.Index < len(sids) {
			sid = sids[f.Index]
		}
		out, err := m.Input(sid, f.Flags, f.PTS, f.DTS, data)
		o := psOut{OutLen: len(out), FNV: fnvHex(out)}
		switch {
		case err == nil:
		case errors.Is(err, ErrUnknownStream):
			o.Ret = -1
		default:
			o.Ret = errnoAssert
		}
		head := out
		if len(head) > 256 {
			head = head[:256]
		}
		o.HeadHex = hex.EncodeToString(head)
		if len(out) <= 4096 {
			o.OutHex = hex.EncodeToString(out)
		}
		outs = append(outs, o)
	}
	return sids, outs, nil
}

// TestMuxMatchesOfficial 把官方 ps_muxer 的输出逐字节对照：PSM 重发节奏、AUD 补充、
// 大帧拆分、时间戳写法、非法流编号与流数量上限。
func TestMuxMatchesOfficial(t *testing.T) {
	var g psGolden
	if err := golden.Load("mpeg_ps", &g); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, c := range g.Cases {
		if c.Op != "mux" || c.Crashed {
			continue
		}
		count++
		sids, outs, err := replayMux(c.Input.Codecs, c.Input.Frames)
		if err != nil {
			t.Fatal(err)
		}
		if !equalInts(sids, c.Expect.Sids) {
			t.Errorf("%s: 流编号 = %v，官方 %v", c.Name, sids, c.Expect.Sids)
		}
		if len(outs) != len(c.Expect.Frames) {
			t.Errorf("%s: 输出 %d 帧，官方 %d", c.Name, len(outs), len(c.Expect.Frames))
			continue
		}
		for i := range outs {
			if outs[i] != c.Expect.Frames[i] {
				t.Errorf("%s 第 %d 帧: ret=%d len=%d fnv=%s，官方 ret=%d len=%d fnv=%s", c.Name, i,
					outs[i].Ret, outs[i].OutLen, outs[i].FNV, c.Expect.Frames[i].Ret, c.Expect.Frames[i].OutLen, c.Expect.Frames[i].FNV)
			}
		}
	}
	if count < 10 {
		t.Fatalf("回放的复用用例只有 %d 条", count)
	}
}
