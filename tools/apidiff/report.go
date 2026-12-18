package apidiff

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

const (
	// TestRoot 是对照测试的顶层测试函数名；它下面两层是「范围/接口名」，叶子就是一个接口在一个范围里的全部用例。
	TestRoot = "TestAPIDiff"

	// GroupReadonly 与 GroupMutating 是叶子测试的两个范围：只读用例对外部服务也能跑，会改状态的用例要 ZLM_ALLOW_MUTATE=1。
	GroupReadonly = "readonly"
	GroupMutating = "mutating"

	// maxEventLineBytes 是 go test -json 输出里单行的长度上限；单行里带着整份差异文字，给得宽一些。
	maxEventLineBytes = 4 << 20

	// maxDetailLines 是报告里每个差异最多保留的行数，防止一次大差异把报告撑爆。
	maxDetailLines = 60

	// maxSummaryChars 是表格里差异摘要的最大字符数。
	maxSummaryChars = 120
)

// Outcome 是一个叶子测试的结果分类。
type Outcome string

const (
	// OutcomePass 表示官方版与 Go 版（或金样）一致。
	OutcomePass Outcome = "pass"
	// OutcomeFail 表示有差异，或者测试没跑完。
	OutcomeFail Outcome = "fail"
	// OutcomePending 表示 Go 版还没实现，已登记负责卡。
	OutcomePending Outcome = "pending"
	// OutcomeNever 表示接口永远不做。
	OutcomeNever Outcome = "never"
	// OutcomeSkip 表示因为别的原因跳过（比如外部服务上没开 ZLM_ALLOW_MUTATE）。
	OutcomeSkip Outcome = "skip"
)

// pendingSkipRe 与 neverSkipRe 识别用例因 Go 版待实现、永不实现而跳过时写的说明文字；
// 前一种和对照测试台的 PendingGo 保持同一个写法。
var (
	pendingSkipRe = regexp.MustCompile(`Go 版待实现 \((ZLM-[1-9][0-9]*)\): (.*)`)
	neverSkipRe   = regexp.MustCompile(`Go 版永不实现: (.*)`)
)

// Row 是报告里的一行：一个接口在一个范围里的结果。
type Row struct {
	API     string  `json:"api"`
	Group   string  `json:"group"`
	Outcome Outcome `json:"outcome"`
	// Card 只在待实现时有值。
	Card string `json:"card,omitempty"`
	// Detail 在有差异时是差异文字，待实现时是去掉标记的条件，永不实现与其他跳过时是原因。
	Detail string `json:"detail,omitempty"`
}

// Report 是一次对照运行的结果汇总。
type Report struct {
	Rows []Row
	// Ignored 是 go test -json 输出里没法解析的行数。
	Ignored int
}

// testEvent 是 go test -json 输出的一行事件里本工具用到的字段。
type testEvent struct {
	Action string
	Test   string
	Output string
}

// leaf 累积一个叶子测试的事件。
type leaf struct {
	api, group string
	action     string
	output     []string
}

// ParseTestJSON 读取 go test -json 的输出，把 TestAPIDiff/<范围>/<接口> 叶子测试汇总成报告。
// 不是 JSON 的行（编译错误、日志）计入 Ignored 不报错；没有出现任何叶子测试说明测试没跑起来，返回错误。
func ParseTestJSON(r io.Reader) (Report, error) {
	leaves := map[string]*leaf{}
	var order []string
	rep := Report{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxEventLineBytes)
	for sc.Scan() {
		var ev testEvent
		if err := json.Unmarshal(bytes.TrimSpace(sc.Bytes()), &ev); err != nil {
			rep.Ignored++
			continue
		}
		l, ok := leafOf(leaves, &order, ev.Test)
		if !ok {
			continue
		}
		switch ev.Action {
		case "output":
			l.output = append(l.output, ev.Output)
		case "pass", "fail", "skip":
			l.action = ev.Action
		}
	}
	if err := sc.Err(); err != nil {
		return Report{}, fmt.Errorf("读取 go test -json 输出: %w", err)
	}
	if len(order) == 0 {
		return Report{}, errors.New("输出里没有找到任何接口的结果，测试可能没有跑起来")
	}
	for _, key := range order {
		rep.Rows = append(rep.Rows, leaves[key].row())
	}
	sortRows(rep.Rows)
	return rep, nil
}

// leafOf 找到（必要时创建）事件所属的叶子测试；不是 TestAPIDiff/<范围>/<接口> 形状的事件返回 false。
func leafOf(leaves map[string]*leaf, order *[]string, test string) (*leaf, bool) {
	parts := strings.Split(test, "/")
	if len(parts) != 3 || parts[0] != TestRoot {
		return nil, false
	}
	if l, ok := leaves[test]; ok {
		return l, true
	}
	l := &leaf{group: parts[1], api: parts[2]}
	leaves[test] = l
	*order = append(*order, test)
	return l, true
}

// row 把叶子测试的事件归类成报告里的一行。
func (l *leaf) row() Row {
	row := Row{API: l.api, Group: l.group}
	switch l.action {
	case "pass":
		row.Outcome = OutcomePass
	case "skip":
		row.Outcome, row.Card, row.Detail = classifySkip(l.output)
	case "fail":
		row.Outcome, row.Detail = OutcomeFail, trimDetail(l.output)
	default:
		row.Outcome, row.Detail = OutcomeFail, "没有得到结果（测试超时或进程崩溃）\n"+trimDetail(l.output)
	}
	return row
}

// classifySkip 根据跳过说明把跳过分成待实现、永不实现和其他。
func classifySkip(output []string) (Outcome, string, string) {
	text := strings.Join(output, "")
	if m := pendingSkipRe.FindStringSubmatch(text); m != nil {
		return OutcomePending, m[1], strings.TrimSpace(m[2])
	}
	if m := neverSkipRe.FindStringSubmatch(text); m != nil {
		return OutcomeNever, "", strings.TrimSpace(m[1])
	}
	return OutcomeSkip, "", skipReason(output)
}

// skipReason 取跳过说明里最后一条有内容的输出行，去掉 go test 自己加的「文件:行号:」前缀。
func skipReason(output []string) string {
	for _, line := range slices.Backward(output) {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "=== ") || strings.HasPrefix(s, "--- ") {
			continue
		}
		if i := strings.Index(s, ".go:"); i >= 0 {
			if j := strings.Index(s[i:], ": "); j >= 0 {
				return strings.TrimSpace(s[i+j+2:])
			}
		}
		return s
	}
	return "未写明原因"
}

// trimDetail 去掉 go test 自己输出的 === 与 --- 行，最多保留 maxDetailLines 行。
func trimDetail(output []string) string {
	var lines []string
	for _, chunk := range output {
		for line := range strings.SplitSeq(strings.TrimRight(chunk, "\n"), "\n") {
			if strings.HasPrefix(line, "=== ") || strings.HasPrefix(line, "--- ") || strings.TrimSpace(line) == "" {
				continue
			}
			lines = append(lines, strings.TrimRight(line, " \t"))
		}
	}
	if len(lines) > maxDetailLines {
		more := len(lines) - maxDetailLines
		lines = append(lines[:maxDetailLines], fmt.Sprintf("……（还有 %d 行没有显示）", more))
	}
	return strings.Join(lines, "\n")
}

// sortRows 按接口名、范围排序，只读在前、会改状态的在后。
func sortRows(rows []Row) {
	slices.SortFunc(rows, func(a, b Row) int {
		return cmp.Or(strings.Compare(a.API, b.API), groupRank(a.Group)-groupRank(b.Group), strings.Compare(a.Group, b.Group))
	})
}

// groupRank 给范围排序：只读 0，会改状态 1，其他 2。
func groupRank(g string) int {
	switch g {
	case GroupReadonly:
		return 0
	case GroupMutating:
		return 1
	}
	return 2
}

// Count 返回某个结果分类的行数。
func (r Report) Count(o Outcome) int {
	n := 0
	for _, row := range r.Rows {
		if row.Outcome == o {
			n++
		}
	}
	return n
}

// Failed 表示报告里是否有差异。
func (r Report) Failed() bool {
	return r.Count(OutcomeFail) > 0
}

// Render 把报告写成 Markdown：汇总、已实现接口的差异表、未实现接口的待办表、永不实现和其他跳过。
func (r Report) Render() string {
	var b strings.Builder
	b.WriteString("# api-diff 对照结果\n\n")
	b.WriteString("| 结果 | 数量 |\n|---|---|\n")
	for _, c := range []struct {
		label string
		out   Outcome
	}{{"一致", OutcomePass}, {"有差异", OutcomeFail}, {"待实现", OutcomePending}, {"永不实现", OutcomeNever}, {"其他跳过", OutcomeSkip}} {
		fmt.Fprintf(&b, "| %s | %d |\n", c.label, r.Count(c.out))
	}
	if r.Ignored > 0 {
		fmt.Fprintf(&b, "\n有 %d 行输出不是 go test -json 事件，已忽略。\n", r.Ignored)
	}
	r.renderDiffs(&b)
	r.renderPending(&b)
	r.renderOther(&b, OutcomeNever, "永不实现的接口", "原因")
	r.renderOther(&b, OutcomeSkip, "其他跳过的用例", "原因")
	return b.String()
}

// rowsOf 返回某个结果分类的全部行。
func (r Report) rowsOf(o Outcome) []Row {
	var out []Row
	for _, row := range r.Rows {
		if row.Outcome == o {
			out = append(out, row)
		}
	}
	return out
}

// renderDiffs 写「已实现接口的差异」：先是一张摘要表，再是每个差异的详情。
func (r Report) renderDiffs(b *strings.Builder) {
	rows := r.rowsOf(OutcomeFail)
	fmt.Fprintf(b, "\n## 已实现接口的差异（%d）\n\n", len(rows))
	if len(rows) == 0 {
		b.WriteString("没有差异。\n")
		return
	}
	b.WriteString("| 接口 | 范围 | 摘要 |\n|---|---|---|\n")
	for _, row := range rows {
		fmt.Fprintf(b, "| %s | %s | %s |\n", cell(row.API), cell(row.Group), cell(summary(row.Detail)))
	}
	for _, row := range rows {
		fmt.Fprintf(b, "\n### %s（%s）\n\n```text\n%s\n```\n", row.API, row.Group, row.Detail)
	}
}

// renderPending 写「未实现接口的待办」：一个接口只写一行，只读和会改状态两个范围的登记合并。
func (r Report) renderPending(b *strings.Builder) {
	seen := map[string]bool{}
	var rows []Row
	for _, row := range r.rowsOf(OutcomePending) {
		if !seen[row.API] {
			seen[row.API] = true
			rows = append(rows, row)
		}
	}
	fmt.Fprintf(b, "\n## 未实现接口的待办（%d）\n\n", len(rows))
	if len(rows) == 0 {
		b.WriteString("没有待办。\n")
		return
	}
	b.WriteString("| 接口 | 负责卡 | 去掉标记的条件 |\n|---|---|---|\n")
	for _, row := range rows {
		fmt.Fprintf(b, "| %s | %s | %s |\n", cell(row.API), cell(row.Card), cell(row.Detail))
	}
}

// renderOther 写永不实现、其他跳过这类只有「接口、范围、原因」的表。
func (r Report) renderOther(b *strings.Builder, o Outcome, title, reasonHead string) {
	rows := r.rowsOf(o)
	fmt.Fprintf(b, "\n## %s（%d）\n\n", title, len(rows))
	if len(rows) == 0 {
		b.WriteString("无。\n")
		return
	}
	fmt.Fprintf(b, "| 接口 | 范围 | %s |\n|---|---|---|\n", reasonHead)
	for _, row := range rows {
		fmt.Fprintf(b, "| %s | %s | %s |\n", cell(row.API), cell(row.Group), cell(row.Detail))
	}
}

// summary 取差异文字的第一行有内容的文字，截到 maxSummaryChars 个字符。
func summary(detail string) string {
	for line := range strings.SplitSeq(detail, "\n") {
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		if r := []rune(s); len(r) > maxSummaryChars {
			return string(r[:maxSummaryChars]) + "…"
		}
		return s
	}
	return ""
}

// cell 让文字能放进 Markdown 表格的单元格：竖线转义，换行变空格。
func cell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	return strings.Join(strings.Fields(s), " ")
}
