package harness

import (
	"fmt"
	"strings"
)

// maxDiffEntries 是一次比对最多打印的差异条数，超出的只报个数，避免整页刷屏。
const maxDiffEntries = 30

// diffGroup 是一条观测上的全部差异：header 是这条观测的标题，lines 是逐项差异。
// lines 为空时 header 本身就是一条完整的差异（比如“种类不同”“观测条数不同”）。
type diffGroup struct {
	header string
	lines  []string
}

// diffOptions 是比对口径的开关。
type diffOptions struct {
	// StrictHeaders 为真时头名大小写和头的先后顺序也比较；默认只比头的有无和值。
	StrictHeaders bool
	// IgnoreStatusReason 为真时状态行只比版本和状态码，不比状态文字。
	IgnoreStatusReason bool
}

// diffObservations 逐条比较金样里的观测和这次运行收集的观测，返回全部差异。
func diffObservations(want, got []observation, opt diffOptions) []diffGroup {
	var groups []diffGroup
	if len(want) != len(got) {
		groups = append(groups, diffObservationCount(want, got))
	}
	for i := range min(len(want), len(got)) {
		if g, ok := diffOneObservation(i+1, want[i], got[i], opt); ok {
			groups = append(groups, g)
		}
	}
	return groups
}

// diffObservationCount 说明观测条数不同，并列出缺少或多出的那几条。
func diffObservationCount(want, got []observation) diffGroup {
	g := diffGroup{header: fmt.Sprintf("观测条数: 期望 %d, 实际 %d", len(want), len(got))}
	for i := len(got); i < len(want); i++ {
		g.lines = append(g.lines, fmt.Sprintf("缺少 #%d %s", i+1, describeObservation(want[i])))
	}
	for i := len(want); i < len(got); i++ {
		g.lines = append(g.lines, fmt.Sprintf("多出 #%d %s", i+1, describeObservation(got[i])))
	}
	return g
}

// diffOneObservation 比较同一位置上的两条观测；没有差异时第二个返回值为 false。
func diffOneObservation(n int, want, got observation, opt diffOptions) (diffGroup, bool) {
	if want.kindName() != got.kindName() {
		return diffGroup{header: fmt.Sprintf("观测 #%d 种类: 期望 %q, 实际 %q", n, want.kindName(), got.kindName())}, true
	}
	var lines []string
	switch w := want.(type) {
	case httpObs:
		lines = diffHTTPObs(w, got.(httpObs), opt)
	case hookObs:
		lines = diffHookObs(w, got.(hookObs), opt)
	case cliObs:
		lines = diffCLIObs(w, got.(cliObs))
	case fileObs:
		lines = diffFileObs(w, got.(fileObs))
	case docObs:
		lines = diffDocObs(w, got.(docObs))
	}
	if len(lines) == 0 {
		return diffGroup{}, false
	}
	return diffGroup{header: fmt.Sprintf("观测 #%d %s", n, describeObservation(want)), lines: lines}, true
}

// describeObservation 用一行文字说明一条观测是什么：种类加上最能认出它的信息；
// 用例作者给观测写了备注（Case.Note）时附在后面，差异报告里就能直接看出是哪一条用例。
func describeObservation(o observation) string {
	switch v := o.(type) {
	case httpObs:
		return withNote(strings.TrimSpace(fmt.Sprintf("http %s %s", v.req.method, v.req.target)), v.note)
	case hookObs:
		return "hook " + v.path
	case cliObs:
		return fmt.Sprintf("cli %v", v.args)
	case fileObs:
		return withNote("file "+v.path, v.note)
	case docObs:
		return withNote("doc "+v.name, v.note)
	}
	return o.kindName()
}

// withNote 在观测说明后面加上备注（全角括号包起来）；没有备注就原样返回。
func withNote(desc, note string) string {
	if note == "" {
		return desc
	}
	return desc + "（" + note + "）"
}

// requestLine 把请求写成请求行的样子。
func requestLine(r encodedHTTPReq) string {
	return strings.TrimSpace(fmt.Sprintf("%s %s %s", r.method, r.target, r.version))
}

// diffRequest 比较两个请求：请求行、全部头（有序）、体。
func diffRequest(want, got encodedHTTPReq, opt diffOptions) []string {
	var out []string
	if w, g := requestLine(want), requestLine(got); w != g {
		out = append(out, fmt.Sprintf("请求行: 期望 %q, 实际 %q", w, g))
	}
	out = append(out, diffHeaders("请求头", want.headers, got.headers, opt.StrictHeaders)...)
	return append(out, diffBody("请求体", want.body, got.body)...)
}

// diffHTTPObs 比较两条 http 观测：状态行、响应头、响应体、是否分块，然后是请求和连接编号。
func diffHTTPObs(want, got httpObs, opt diffOptions) []string {
	var out []string
	wr, gr := want.resp.reason, got.resp.reason
	if opt.IgnoreStatusReason {
		wr, gr = "", ""
	}
	wl := fmt.Sprintf("%s %d %s", want.resp.version, want.resp.status, wr)
	gl := fmt.Sprintf("%s %d %s", got.resp.version, got.resp.status, gr)
	if wl != gl {
		out = append(out, fmt.Sprintf("状态行: 期望 %q, 实际 %q", wl, gl))
	}
	out = append(out, diffHeaders("响应头", want.resp.headers, got.resp.headers, opt.StrictHeaders)...)
	out = append(out, diffBody("响应体", want.resp.body, got.resp.body)...)
	if want.resp.chunked != got.resp.chunked {
		out = append(out, fmt.Sprintf("分块传输: 期望 %t, 实际 %t", want.resp.chunked, got.resp.chunked))
	}
	out = append(out, diffRequest(want.req, got.req, opt)...)
	if want.conn != got.conn {
		out = append(out, fmt.Sprintf("连接编号: 期望 %d, 实际 %d", want.conn, got.conn))
	}
	if want.connSeq != got.connSeq {
		out = append(out, fmt.Sprintf("连接内请求序号: 期望 %d, 实际 %d", want.connSeq, got.connSeq))
	}
	return out
}

// diffHookObs 比较两条 hook 观测：路径、序号、请求行、全部头（有序）、体。
func diffHookObs(want, got hookObs, opt diffOptions) []string {
	var out []string
	if want.path != got.path {
		out = append(out, fmt.Sprintf("路径: 期望 %q, 实际 %q", want.path, got.path))
	}
	if want.index != got.index {
		out = append(out, fmt.Sprintf("序号: 期望 %d, 实际 %d", want.index, got.index))
	}
	return append(out, diffRequest(want.req, got.req, opt)...)
}

// diffCLIObs 比较两条 cli 观测：参数、退出码、标准输出、标准错误。
func diffCLIObs(want, got cliObs) []string {
	var out []string
	if w, g := fmt.Sprintf("%v", want.args), fmt.Sprintf("%v", got.args); w != g {
		out = append(out, fmt.Sprintf("参数: 期望 %s, 实际 %s", w, g))
	}
	if want.exit != got.exit {
		out = append(out, fmt.Sprintf("退出码: 期望 %d, 实际 %d", want.exit, got.exit))
	}
	out = append(out, diffBody("stdout", want.stdout, got.stdout)...)
	return append(out, diffBody("stderr", want.stderr, got.stderr)...)
}

// diffFileObs 比较两条 file 观测：路径、是否存在、大小、sha256、内容。
func diffFileObs(want, got fileObs) []string {
	var out []string
	if want.path != got.path {
		out = append(out, fmt.Sprintf("路径: 期望 %q, 实际 %q", want.path, got.path))
	}
	if want.exists != got.exists {
		out = append(out, fmt.Sprintf("存在: 期望 %t, 实际 %t", want.exists, got.exists))
	}
	if want.size != got.size {
		out = append(out, fmt.Sprintf("大小: 期望 %d, 实际 %d", want.size, got.size))
	}
	if want.sha256 != got.sha256 {
		out = append(out, fmt.Sprintf("sha256: 期望 %q, 实际 %q", want.sha256, got.sha256))
	}
	return append(out, diffBody("内容", want.content, got.content)...)
}

// diffCount 返回差异总条数；没有明细的组（标题本身就是差异）算一条。
func diffCount(groups []diffGroup) int {
	total := 0
	for _, g := range groups {
		total += max(len(g.lines), 1)
	}
	return total
}

// formatDiff 把差异组排成最终的文字，最多 maxDiffEntries 条，超出的写“其余 N 条已省略”。
func formatDiff(groups []diffGroup) string {
	total := diffCount(groups)
	var out []string
	printed := 0
	for _, g := range groups {
		if printed >= maxDiffEntries {
			break
		}
		out = append(out, g.header)
		if len(g.lines) == 0 {
			printed++
			continue
		}
		n := min(len(g.lines), maxDiffEntries-printed)
		for _, l := range g.lines[:n] {
			out = append(out, "  "+l)
		}
		printed += n
	}
	if total > printed {
		out = append(out, fmt.Sprintf("（其余 %d 条已省略）", total-printed))
	}
	return strings.Join(out, "\n")
}
