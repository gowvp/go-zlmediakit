package mediadiff

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

// annexB 构造带指定 NAL 头字节的 AnnexB 数据（每个 NAL 后面跟一个字节负载）。
func annexB(headers ...byte) []byte {
	var b []byte
	for _, h := range headers {
		b = append(b, 0, 0, 0, 1, h, 0xAA)
	}
	return b
}

// sample 构造一份内存里的媒体：一条 h264 视频轨（15 帧，每 5 帧一个关键帧，帧间隔 100 毫秒）和一条 aac 音频轨（20 包）。
func sample() *probe.Media {
	m := &probe.Media{
		Streams: []probe.Stream{
			{Index: 0, Type: "video", Codec: "h264", Width: 320, Height: 240, FrameRate: 10},
			{Index: 1, Type: "audio", Codec: "aac", SampleRate: 44100, Channels: 2},
		},
		DurationMs: 1500,
	}
	for i := range 15 {
		p := probe.Packet{Stream: 0, DTSMs: int64(i) * 100, PTSMs: int64(i)*100 + 200, HasDTS: true, HasPTS: true, Size: 1000 + i, Key: i%5 == 0}
		if p.Key {
			p.Data = annexB(0x67, 0x68, 0x65)
		} else {
			p.Data = annexB(0x41)
		}
		m.Packets = append(m.Packets, p)
	}
	for i := range 20 {
		m.Packets = append(m.Packets, probe.Packet{Stream: 1, DTSMs: int64(i) * 23, PTSMs: int64(i) * 23, HasDTS: true, HasPTS: true, Size: 200, Key: true})
	}
	return m
}

// clone 深拷贝一份媒体，方便在副本上做修改。
func clone(m *probe.Media) *probe.Media {
	c := &probe.Media{DurationMs: m.DurationMs}
	c.Streams = append(c.Streams, m.Streams...)
	for _, p := range m.Packets {
		p.Data = append([]byte(nil), p.Data...)
		c.Packets = append(c.Packets, p)
	}
	return c
}

// videoPacketIndex 返回视频轨第 n 个包（从 0 起）在 Packets 里的下标。
func videoPacketIndex(m *probe.Media, n int) int {
	seen := 0
	for i, p := range m.Packets {
		if p.Stream != 0 {
			continue
		}
		if seen == n {
			return i
		}
		seen++
	}
	return -1
}

// diffTexts 把报告里每条差异转成文字，方便逐条核对。
func diffTexts(r Report) []string {
	out := make([]string, len(r.Diffs))
	for i, d := range r.Diffs {
		out[i] = d.String()
	}
	return out
}

// expectDiffs 核对报告的差异文字和预期完全一致（顺序也一致）。
func expectDiffs(t *testing.T, r Report, want ...string) {
	t.Helper()
	got := diffTexts(r)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("差异不符\n期望:\n%s\n实际:\n%s", strings.Join(want, "\n"), strings.Join(got, "\n"))
	}
	if r.Equal() != (len(want) == 0) {
		t.Fatalf("Equal() = %v，差异 %d 条", r.Equal(), len(want))
	}
}

// TestCompare_identical 对自己零差异，String 写“没有差异”。
func TestCompare_identical(t *testing.T) {
	m := sample()
	r := Compare(m, clone(m), Options{RequireInbandConfig: true, CompareSizes: true})
	expectDiffs(t, r)
	if r.String() != "没有差异" {
		t.Fatalf("String = %q", r.String())
	}
}

// TestCompare_streams 轨道级差异：个数、类型、编码、宽高、帧率、采样率、声道，逐项指出。
func TestCompare_streams(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(m *probe.Media)
		opts   Options
		want   []string
	}{
		{"编码不同", func(m *probe.Media) { m.Streams[0].Codec = "hevc" }, Options{}, []string{"轨道 0 编码: A=h264 B=hevc"}},
		{"宽不同", func(m *probe.Media) { m.Streams[0].Width = 640 }, Options{}, []string{"轨道 0 宽: A=320 B=640"}},
		{"高不同", func(m *probe.Media) { m.Streams[0].Height = 480 }, Options{}, []string{"轨道 0 高: A=240 B=480"}},
		{"采样率不同", func(m *probe.Media) { m.Streams[1].SampleRate = 48000 }, Options{}, []string{"轨道 1 采样率: A=44100 B=48000"}},
		{"声道不同", func(m *probe.Media) { m.Streams[1].Channels = 1 }, Options{}, []string{"轨道 1 声道: A=2 B=1"}},
		{"类型不同", func(m *probe.Media) { m.Streams[1].Type = "video" }, Options{}, []string{"轨道 1 类型: A=audio B=video"}},
		{"帧率在容差内", func(m *probe.Media) { m.Streams[0].FrameRate = 10.4 }, Options{FrameRateTolerance: 0.5}, nil},
		{"帧率超容差", func(m *probe.Media) { m.Streams[0].FrameRate = 11 }, Options{FrameRateTolerance: 0.5}, []string{"轨道 0 帧率: A=10 B=11"}},
		{"帧率恰在容差边界", func(m *probe.Media) { m.Streams[0].FrameRate = 10.5 }, Options{FrameRateTolerance: 0.5}, nil},
		{"轨道数不同", func(m *probe.Media) { m.Streams = m.Streams[:1] }, Options{}, []string{"轨道数: A=2 B=1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := clone(sample())
			tc.mutate(b)
			expectDiffs(t, Compare(sample(), b, tc.opts), tc.want...)
		})
	}
}

// TestCompare_frameTimes 帧级时间戳差异：改 DTS、改 PTS、容差边界，都指向正确的帧。
func TestCompare_frameTimes(t *testing.T) {
	t.Run("改一帧的DTS", func(t *testing.T) {
		b := clone(sample())
		b.Packets[videoPacketIndex(b, 7)].DTSMs += 50
		expectDiffs(t, Compare(sample(), b, Options{}), "轨道 0 第 8 帧 DTS: A=700 B=750")
	})
	t.Run("改一帧的PTS", func(t *testing.T) {
		b := clone(sample())
		b.Packets[videoPacketIndex(b, 3)].PTSMs -= 30
		expectDiffs(t, Compare(sample(), b, Options{}), "轨道 0 第 4 帧 PTS: A=500 B=470")
	})
	t.Run("容差边界", func(t *testing.T) {
		b := clone(sample())
		b.Packets[videoPacketIndex(b, 2)].DTSMs += 2
		expectDiffs(t, Compare(sample(), b, Options{TimestampToleranceMs: 2}))
		expectDiffs(t, Compare(sample(), b, Options{TimestampToleranceMs: 1}), "轨道 0 第 3 帧 DTS: A=200 B=202")
	})
}

// TestCompare_frames 帧级结构差异：删一帧、挪关键帧、改大小、音频帧，都指向正确的帧。
func TestCompare_frames(t *testing.T) {
	t.Run("删一帧", func(t *testing.T) {
		b := clone(sample())
		i := videoPacketIndex(b, 12)
		b.Packets = append(b.Packets[:i], b.Packets[i+1:]...)
		// 删帧后后面的帧整体错位，只报第一处错位的帧，不把后面每一帧都报一遍。
		expectDiffs(t, Compare(sample(), b, Options{}),
			"轨道 0 帧数: A=15 B=14",
			"轨道 0 第 13 帧 DTS: A=1200 B=1300",
			"轨道 0 第 13 帧 PTS: A=1400 B=1500")
	})
	t.Run("挪关键帧", func(t *testing.T) {
		b := clone(sample())
		b.Packets[videoPacketIndex(b, 5)].Key = false
		b.Packets[videoPacketIndex(b, 6)].Key = true
		expectDiffs(t, Compare(sample(), b, Options{}),
			"轨道 0 第 6 帧 关键帧: A=是 B=否",
			"轨道 0 第 7 帧 关键帧: A=否 B=是")
	})
	t.Run("改大小默认不比", func(t *testing.T) {
		b := clone(sample())
		b.Packets[videoPacketIndex(b, 4)].Size++
		expectDiffs(t, Compare(sample(), b, Options{}))
		expectDiffs(t, Compare(sample(), b, Options{CompareSizes: true}), "轨道 0 第 5 帧 大小: A=1004 B=1005")
	})
	t.Run("音频帧也比", func(t *testing.T) {
		b := clone(sample())
		b.Packets[15+9].DTSMs += 5
		expectDiffs(t, Compare(sample(), b, Options{}), "轨道 1 第 10 帧 DTS: A=207 B=212")
	})
}

// TestCompare_skipAndRebase 两边拉流起点不同：SkipFrames 丢掉开头的帧，Rebase 把首帧时间对到 0。
func TestCompare_skipAndRebase(t *testing.T) {
	a := sample()
	b := clone(sample())
	var kept []probe.Packet
	for _, p := range b.Packets {
		if p.Stream == 0 && p.DTSMs < 500 { // 视频从第 6 帧（关键帧）开始
			continue
		}
		p.DTSMs, p.PTSMs = p.DTSMs+90000, p.PTSMs+90000 // 起点不同，时间戳整体平移
		kept = append(kept, p)
	}
	b.Packets = kept
	// 两边视频帧数不同，音频照旧；只比视频，并丢掉 A 开头 5 帧。
	r := Compare(a, b, Options{SkipFramesA: 5, Only: "video"})
	expectDiffs(t, r)
	if r := Compare(a, b, Options{SkipFramesA: 5, NoRebase: true, Only: "video"}); r.Equal() {
		t.Fatal("不做 Rebase 时平移的时间戳应当报差异")
	}
	if r := Compare(a, b, Options{Only: "video"}); r.Equal() {
		t.Fatal("不丢帧时帧数不同应当报差异")
	}
}

// TestCompare_firstKeyframe 首帧必须是关键帧（默认），AllowNonKeyFirstFrame 放行。
func TestCompare_firstKeyframe(t *testing.T) {
	b := clone(sample())
	b.Packets[videoPacketIndex(b, 0)].Key = false
	r := Compare(sample(), b, Options{})
	expectDiffs(t, r,
		"轨道 0 第 1 帧 关键帧: A=是 B=否",
		"轨道 0 首帧是否关键帧: A=是 B=否")
	r = Compare(sample(), b, Options{AllowNonKeyFirstFrame: true})
	expectDiffs(t, r, "轨道 0 第 1 帧 关键帧: A=是 B=否")
	both := clone(sample())
	both.Packets[videoPacketIndex(both, 0)].Key = false
	expectDiffs(t, Compare(both, b, Options{}), "轨道 0 首帧是否关键帧: A=否 B=否")
}

// TestCompare_inbandConfig 打开 RequireInbandConfig 后，关键帧前必须带参数集；没有包数据也要提示。
func TestCompare_inbandConfig(t *testing.T) {
	b := clone(sample())
	b.Packets[videoPacketIndex(b, 5)].Data = annexB(0x65)
	expectDiffs(t, Compare(sample(), b, Options{}))
	expectDiffs(t, Compare(sample(), b, Options{RequireInbandConfig: true}), "轨道 0 第 6 帧 关键帧带参数集: A=是 B=否")
	noData := clone(sample())
	noData.Packets[videoPacketIndex(noData, 0)].Data = nil
	expectDiffs(t, Compare(sample(), noData, Options{RequireInbandConfig: true}), "轨道 0 第 1 帧 关键帧带参数集: A=是 B=无包数据")
	bad := clone(sample())
	bad.Packets[videoPacketIndex(bad, 0)].Data = []byte{1}
	expectDiffs(t, Compare(sample(), bad, Options{RequireInbandConfig: true}), "轨道 0 第 1 帧 关键帧带参数集: A=是 B=无法解析")
}

// TestCompare_duration 时长按容差比较，边界上通过。
func TestCompare_duration(t *testing.T) {
	b := clone(sample())
	b.DurationMs = 1530
	expectDiffs(t, Compare(sample(), b, Options{DurationToleranceMs: 30}))
	expectDiffs(t, Compare(sample(), b, Options{DurationToleranceMs: 29}), "时长: A=1500 B=1530")
}

// TestCompare_only 只比较指定类型的轨道。
func TestCompare_only(t *testing.T) {
	b := clone(sample())
	b.Packets[15+3].DTSMs += 100
	expectDiffs(t, Compare(sample(), b, Options{Only: "video"}))
	expectDiffs(t, Compare(sample(), b, Options{Only: "audio"}), "轨道 1 第 4 帧 DTS: A=69 B=169")
}

// TestReport_string 报告把差异逐行写出来，最多 maxPrinted 条，其余写“还有 N 条”。
func TestReport_string(t *testing.T) {
	var r Report
	for i := range maxPrinted + 5 {
		r.Diffs = append(r.Diffs, Diff{Stream: 0, Frame: i + 1, Field: "DTS", A: "1", B: "2"})
	}
	lines := strings.Split(r.String(), "\n")
	if len(lines) != maxPrinted+1 || lines[maxPrinted] != "（还有 5 条差异未列出）" {
		t.Fatalf("行数 %d 末行 %q", len(lines), lines[len(lines)-1])
	}
}

// TestCompare_realFiles 用仓库里的样片：同一文件对自己零差异；H.264 与 H.265 样片编码不同。
func TestCompare_realFiles(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("本机没有 ffprobe")
	}
	dir := filepath.Join("..", "..", "testdata", "media")
	a, err := probe.Run(context.Background(), filepath.Join(dir, "h264_aac.mp4"), probe.Options{ShowData: true})
	if err != nil {
		t.Fatal(err)
	}
	same, err := probe.Run(context.Background(), filepath.Join(dir, "h264_aac.mp4"), probe.Options{ShowData: true})
	if err != nil {
		t.Fatal(err)
	}
	expectDiffs(t, Compare(a, same, Options{CompareSizes: true}))
	h, err := probe.Run(context.Background(), filepath.Join(dir, "h265_aac.mp4"), probe.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r := Compare(a, h, Options{}); r.Equal() || !strings.Contains(r.String(), "轨道 0 编码: A=h264 B=hevc") {
		t.Fatalf("H.264 与 H.265 应当报编码不同:\n%s", r.String())
	}
}
