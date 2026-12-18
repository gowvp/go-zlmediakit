// Package mediadiff 比较两份媒体（官方版和 Go 版输出的同一路流）的轨道参数与逐帧信息，
// 给出逐条差异。容差都显式传入，默认全部严格相等。
package mediadiff

import (
	"fmt"
	"math"
	"strings"

	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

const (
	// maxPrinted 是 Report.String 最多逐条列出的差异数，防止两路流完全不同时刷屏。
	maxPrinted = 50
	// globalStream 表示这条差异不属于某条轨道（轨道数、时长）。
	globalStream = -1
	// videoType 是 ffprobe 里视频轨的 codec_type。
	videoType = "video"
	// yes、no、missing 是报告里的文字。
	yes     = "是"
	no      = "否"
	missing = "无"
)

// Options 是比较时的容差和开关。零值表示全部严格相等、帧大小不比、不检查参数集。
type Options struct {
	// TimestampToleranceMs 是 PTS/DTS 允许的绝对误差（毫秒）。
	TimestampToleranceMs int64
	// DurationToleranceMs 是整体时长允许的绝对误差（毫秒）。
	DurationToleranceMs int64
	// FrameRateTolerance 是帧率允许的绝对误差。
	FrameRateTolerance float64
	// CompareSizes 为真时逐帧比较字节数。不同编码器参数下帧大小本来就可能不同，所以默认不比。
	CompareSizes bool
	// RequireInbandConfig 为真时，两边的关键帧都要比较“包里是否带齐参数集”，需要 probe.Options.ShowData。
	RequireInbandConfig bool
	// AllowNonKeyFirstFrame 为真时不检查视频首帧是否关键帧。
	AllowNonKeyFirstFrame bool
	// NoRebase 为真时不把时间戳平移到以 0 开始。默认平移，因为两路拉流的起点本来就不同。
	NoRebase bool
	// SkipFramesA、SkipFramesB 丢掉 A、B 每条视频轨开头的若干帧，用来对齐两边拉流的起点。
	SkipFramesA, SkipFramesB int
	// Only 只比较该类型的轨道（video 或 audio），空表示都比。
	Only string
}

// Diff 是一条差异。Stream 为 -1 表示全局差异；Frame 为 0 表示轨道级差异，否则是从 1 起的帧序号。
type Diff struct {
	Stream int
	Frame  int
	Field  string
	A, B   string
}

// String 把差异写成一行文字。
func (d Diff) String() string {
	switch {
	case d.Stream == globalStream:
		return fmt.Sprintf("%s: A=%s B=%s", d.Field, d.A, d.B)
	case d.Frame == 0:
		return fmt.Sprintf("轨道 %d %s: A=%s B=%s", d.Stream, d.Field, d.A, d.B)
	}
	return fmt.Sprintf("轨道 %d 第 %d 帧 %s: A=%s B=%s", d.Stream, d.Frame, d.Field, d.A, d.B)
}

// Report 是一次比较的全部差异，按产生顺序排列。
type Report struct {
	Diffs []Diff
}

// Equal 没有任何差异时为真。
func (r Report) Equal() bool { return len(r.Diffs) == 0 }

// String 逐行列出差异（最多 maxPrinted 条），没有差异时写“没有差异”。
func (r Report) String() string {
	if r.Equal() {
		return "没有差异"
	}
	var lines []string
	for i, d := range r.Diffs {
		if i == maxPrinted {
			lines = append(lines, fmt.Sprintf("（还有 %d 条差异未列出）", len(r.Diffs)-maxPrinted))
			break
		}
		lines = append(lines, d.String())
	}
	return strings.Join(lines, "\n")
}

// side 是一份媒体里参与比较的一条轨道和它的包（已丢帧、已平移时间戳）。
type side struct {
	stream  probe.Stream
	packets []probe.Packet
}

// Compare 比较 a 和 b：先比轨道数和总时长，再按顺序逐条轨道比较参数和逐帧信息。
func Compare(a, b *probe.Media, opt Options) Report {
	var r Report
	sa, sb := selectSides(a, opt.Only, opt.SkipFramesA, !opt.NoRebase), selectSides(b, opt.Only, opt.SkipFramesB, !opt.NoRebase)
	if len(sa) != len(sb) {
		r.add(globalStream, 0, "轨道数", len(sa), len(sb))
	}
	if abs64(a.DurationMs-b.DurationMs) > opt.DurationToleranceMs {
		r.add(globalStream, 0, "时长", a.DurationMs, b.DurationMs)
	}
	for i := range min(len(sa), len(sb)) {
		compareStream(&r, sa[i], sb[i], opt)
	}
	return r
}

// add 追加一条差异，值统一用 %v 写成文字。
func (r *Report) add(stream, frame int, field string, a, b any) {
	r.Diffs = append(r.Diffs, Diff{Stream: stream, Frame: frame, Field: field, A: fmt.Sprint(a), B: fmt.Sprint(b)})
}

// selectSides 取出参与比较的轨道；视频轨丢掉开头 skip 帧；rebase 为真时整份媒体用同一个偏移把时间戳平移到以 0 开始，
// 这样音视频之间的相对时间差还保留着。
func selectSides(m *probe.Media, only string, skip int, rebase bool) []side {
	var out []side
	for _, s := range m.Streams {
		if only != "" && s.Type != only {
			continue
		}
		pk := m.PacketsOf(s.Index)
		if s.Type == videoType {
			pk = pk[min(skip, len(pk)):]
		}
		out = append(out, side{stream: s, packets: pk})
	}
	if rebase {
		rebaseSides(out)
	}
	return out
}

// rebaseSides 把所有轨道的时间戳减去“各轨首包 DTS（没有就用 PTS）里最小的那个”。
func rebaseSides(sides []side) {
	base, found := int64(0), false
	for _, s := range sides {
		if len(s.packets) == 0 {
			continue
		}
		first := s.packets[0]
		t := first.DTSMs
		if !first.HasDTS {
			t = first.PTSMs
		}
		if !found || t < base {
			base, found = t, true
		}
	}
	for _, s := range sides {
		for i := range s.packets {
			s.packets[i].DTSMs -= base
			s.packets[i].PTSMs -= base
		}
	}
}

// compareStream 比较一对轨道：参数、帧数与逐帧、首帧关键帧、参数集。
func compareStream(r *Report, a, b side, opt Options) {
	idx := a.stream.Index
	compareParams(r, a.stream, b.stream, opt)
	if len(a.packets) != len(b.packets) {
		r.add(idx, 0, "帧数", len(a.packets), len(b.packets))
	}
	compareFrames(r, idx, a.packets, b.packets, opt)
	if a.stream.Type != videoType {
		return
	}
	if !opt.AllowNonKeyFirstFrame && len(a.packets) > 0 && len(b.packets) > 0 && !(a.packets[0].Key && b.packets[0].Key) {
		r.add(idx, 0, "首帧是否关键帧", yesNo(a.packets[0].Key), yesNo(b.packets[0].Key))
	}
	if opt.RequireInbandConfig {
		compareInbandConfig(r, idx, a, b)
	}
}

// compareParams 比较轨道级参数。
func compareParams(r *Report, a, b probe.Stream, opt Options) {
	i := a.Index
	if a.Type != b.Type {
		r.add(i, 0, "类型", a.Type, b.Type)
	}
	if a.Codec != b.Codec {
		r.add(i, 0, "编码", a.Codec, b.Codec)
	}
	if a.Width != b.Width {
		r.add(i, 0, "宽", a.Width, b.Width)
	}
	if a.Height != b.Height {
		r.add(i, 0, "高", a.Height, b.Height)
	}
	if math.Abs(a.FrameRate-b.FrameRate) > opt.FrameRateTolerance {
		r.add(i, 0, "帧率", a.FrameRate, b.FrameRate)
	}
	if a.SampleRate != b.SampleRate {
		r.add(i, 0, "采样率", a.SampleRate, b.SampleRate)
	}
	if a.Channels != b.Channels {
		r.add(i, 0, "声道", a.Channels, b.Channels)
	}
}

// compareFrames 逐帧比较共有的部分。两边帧数不同时，后面的帧会整体错位，所以只报第一处有差异的帧就停。
func compareFrames(r *Report, stream int, a, b []probe.Packet, opt Options) {
	stopAtFirst := len(a) != len(b)
	for i := range min(len(a), len(b)) {
		before := len(r.Diffs)
		compareFrame(r, stream, i+1, a[i], b[i], opt)
		if stopAtFirst && len(r.Diffs) > before {
			return
		}
	}
}

// compareFrame 比较一帧：DTS、PTS、大小、关键帧标志。
func compareFrame(r *Report, stream, n int, a, b probe.Packet, opt Options) {
	compareTime(r, stream, n, "DTS", a.HasDTS, b.HasDTS, a.DTSMs, b.DTSMs, opt.TimestampToleranceMs)
	compareTime(r, stream, n, "PTS", a.HasPTS, b.HasPTS, a.PTSMs, b.PTSMs, opt.TimestampToleranceMs)
	if opt.CompareSizes && a.Size != b.Size {
		r.add(stream, n, "大小", a.Size, b.Size)
	}
	if a.Key != b.Key {
		r.add(stream, n, "关键帧", yesNo(a.Key), yesNo(b.Key))
	}
}

// compareTime 比较一个时间戳：一边有一边没有算差异；都有时按容差比较（等于容差算通过）。
func compareTime(r *Report, stream, n int, field string, hasA, hasB bool, a, b, tol int64) {
	switch {
	case hasA != hasB:
		r.add(stream, n, field, valueOrMissing(hasA, a), valueOrMissing(hasB, b))
	case hasA && abs64(a-b) > tol:
		r.add(stream, n, field, a, b)
	}
}

// compareInbandConfig 对两边都是关键帧的帧对，比较包里是否带齐参数集；状态不同才报。
func compareInbandConfig(r *Report, stream int, a, b side) {
	for i := range min(len(a.packets), len(b.packets)) {
		pa, pb := a.packets[i], b.packets[i]
		if !pa.Key || !pb.Key {
			continue
		}
		sa, sb := configState(a.stream.Codec, pa), configState(b.stream.Codec, pb)
		if sa != sb {
			r.add(stream, i+1, "关键帧带参数集", sa, sb)
		}
	}
}

// configState 返回一个关键帧的参数集状态：是、否、无包数据、无法解析。
func configState(codec string, p probe.Packet) string {
	if len(p.Data) == 0 {
		return "无包数据"
	}
	ok, err := probe.HasParameterSets(codec, p.Data)
	if err != nil {
		return "无法解析"
	}
	return yesNo(ok)
}

// valueOrMissing 有值就写数字，没有写“无”。
func valueOrMissing(has bool, v int64) string {
	if !has {
		return missing
	}
	return fmt.Sprint(v)
}

// yesNo 把布尔值写成“是/否”。
func yesNo(v bool) string {
	if v {
		return yes
	}
	return no
}

// abs64 返回 int64 的绝对值。
func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
