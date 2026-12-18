package apidiff

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// events 把一组 {动作, 测试名, 输出} 写成 go test -json 风格的多行文本。
func events(rows ...[3]string) string {
	var b strings.Builder
	for _, r := range rows {
		line, err := json.Marshal(map[string]string{"Action": r[0], "Test": r[1], "Output": r[2]})
		if err != nil {
			panic(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// sampleStream 返回一份覆盖各种结果的 go test -json 输出。
func sampleStream() string {
	const root = TestRoot
	return events(
		[3]string{"run", root, ""},
		[3]string{"run", root + "/readonly", ""},
		[3]string{"run", root + "/readonly/getMediaList", ""},
		[3]string{"pass", root + "/readonly/getMediaList", ""},
		[3]string{"run", root + "/readonly/getApiList", ""},
		[3]string{"output", root + "/readonly/getApiList", "=== RUN   TestAPIDiff/readonly/getApiList\n"},
		[3]string{"output", root + "/readonly/getApiList", "    apidiff_test.go:90: 不一致（共 1 处）:\n"},
		[3]string{"output", root + "/readonly/getApiList", "      style/get 响应体 | 期望 A 实际 B\n"},
		[3]string{"output", root + "/readonly/getApiList", "--- FAIL: TestAPIDiff/readonly/getApiList (0.1s)\n"},
		[3]string{"fail", root + "/readonly/getApiList", ""},
		[3]string{"output", root + "/readonly/addStreamProxy", "    apidiff_test.go:50: Go 版待实现 (ZLM-60): 实现 addStreamProxy 后删除\n"},
		[3]string{"skip", root + "/readonly/addStreamProxy", ""},
		[3]string{"output", root + "/mutating/addStreamProxy", "    apidiff_test.go:50: Go 版待实现 (ZLM-60): 实现 addStreamProxy 后删除\n"},
		[3]string{"skip", root + "/mutating/addStreamProxy", ""},
		[3]string{"output", root + "/mutating/kick_sessions", "    external.go:300: 用例会改动外部服务（踢连接），设置 ZLM_ALLOW_MUTATE=1 才执行\n"},
		[3]string{"skip", root + "/mutating/kick_sessions", ""},
		[3]string{"output", root + "/readonly/searchOnvifDevice", "    apidiff_test.go:60: Go 版永不实现: 永久不做 ONVIF\n"},
		[3]string{"skip", root + "/readonly/searchOnvifDevice", ""},
		[3]string{"run", root + "/readonly/crashed", ""},
		[3]string{"output", root + "/readonly/crashed", "panic: boom\n"},
		[3]string{"pass", "TestOther/readonly/x", ""},
		[3]string{"fail", root, ""},
	)
}

// TestParseTestJSON_classifies 验证报告把每个叶子测试归类：一致、有差异（带细节并去掉 go test 自己的 === --- 行）、
// 待实现（取出卡号与条件）、其他跳过（取出原因）、没有结果（崩溃）；别的测试和中间层测试不算。
func TestParseTestJSON_classifies(t *testing.T) {
	input := "编译警告，不是 JSON\n" + sampleStream()
	rep, err := ParseTestJSON(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Ignored != 1 || len(rep.Rows) != 7 {
		t.Fatalf("Ignored=%d 行数=%d，期望 1 和 7", rep.Ignored, len(rep.Rows))
	}
	byKey := map[string]Row{}
	for _, r := range rep.Rows {
		byKey[r.Group+"/"+r.API] = r
	}
	if r := byKey["readonly/getMediaList"]; r.Outcome != OutcomePass {
		t.Errorf("getMediaList = %+v", r)
	}
	if r := byKey["readonly/getApiList"]; r.Outcome != OutcomeFail || strings.Contains(r.Detail, "=== RUN") ||
		!strings.Contains(r.Detail, "style/get 响应体") {
		t.Errorf("getApiList = %+v", r)
	}
	if r := byKey["mutating/addStreamProxy"]; r.Outcome != OutcomePending || r.Card != "ZLM-60" || r.Detail != "实现 addStreamProxy 后删除" {
		t.Errorf("addStreamProxy = %+v", r)
	}
	if r := byKey["mutating/kick_sessions"]; r.Outcome != OutcomeSkip || !strings.Contains(r.Detail, "ZLM_ALLOW_MUTATE=1") {
		t.Errorf("kick_sessions = %+v", r)
	}
	if r := byKey["readonly/searchOnvifDevice"]; r.Outcome != OutcomeNever || r.Detail != "永久不做 ONVIF" || r.Card != "" {
		t.Errorf("searchOnvifDevice = %+v", r)
	}
	if r := byKey["readonly/crashed"]; r.Outcome != OutcomeFail || !strings.Contains(r.Detail, "没有得到结果") || !strings.Contains(r.Detail, "panic: boom") {
		t.Errorf("crashed = %+v", r)
	}
}

// TestParseTestJSON_orderAndCounts 验证行按接口名排序、同名接口只读在前；Count 与 Failed 按分类统计。
func TestParseTestJSON_orderAndCounts(t *testing.T) {
	rep, err := ParseTestJSON(strings.NewReader(sampleStream()))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rep.Rows {
		got = append(got, r.API+"/"+r.Group)
	}
	want := "addStreamProxy/readonly addStreamProxy/mutating crashed/readonly getApiList/readonly getMediaList/readonly kick_sessions/mutating searchOnvifDevice/readonly"
	if strings.Join(got, " ") != want {
		t.Fatalf("顺序 = %v", got)
	}
	if rep.Count(OutcomePass) != 1 || rep.Count(OutcomeFail) != 2 || rep.Count(OutcomePending) != 2 || rep.Count(OutcomeNever) != 1 || rep.Count(OutcomeSkip) != 1 || !rep.Failed() {
		t.Errorf("统计不对: pass=%d fail=%d pending=%d never=%d skip=%d", rep.Count(OutcomePass), rep.Count(OutcomeFail), rep.Count(OutcomePending), rep.Count(OutcomeNever), rep.Count(OutcomeSkip))
	}
}

// TestParseTestJSON_errors 验证两种出错：没有任何接口结果（测试没跑起来）；单行超过上限。
func TestParseTestJSON_errors(t *testing.T) {
	if _, err := ParseTestJSON(strings.NewReader(events([3]string{"pass", "TestOther", ""}))); err == nil || !strings.Contains(err.Error(), "没有跑起来") {
		t.Errorf("没有接口结果的错误 = %v", err)
	}
	if _, err := ParseTestJSON(strings.NewReader("")); err == nil {
		t.Error("空输入应当报错")
	}
	long := strings.Repeat("x", maxEventLineBytes+10)
	if _, err := ParseTestJSON(strings.NewReader(long)); err == nil || !strings.Contains(err.Error(), "读取") {
		t.Errorf("超长行的错误 = %v", err)
	}
}

// TestTrimDetail_limitsLines 验证差异细节最多保留 maxDetailLines 行，多出来的写明还有多少行没显示。
func TestTrimDetail_limitsLines(t *testing.T) {
	var out []string
	for i := range maxDetailLines + 7 {
		out = append(out, fmt.Sprintf("    line %d\n", i))
	}
	got := trimDetail(out)
	lines := strings.Split(got, "\n")
	if len(lines) != maxDetailLines+1 || !strings.Contains(lines[len(lines)-1], "还有 7 行没有显示") {
		t.Fatalf("行数 = %d，末行 = %q", len(lines), lines[len(lines)-1])
	}
}

// TestSkipReason 验证取跳过原因：去掉 go test 的「文件:行号:」前缀，跳过没有内容的行，什么都没有时写「未写明原因」。
func TestSkipReason(t *testing.T) {
	cases := []struct {
		out  []string
		want string
	}{
		{[]string{"=== RUN x\n", "    ext.go:12: 原因在这里\n"}, "原因在这里"},
		{[]string{"没有前缀的原因\n", "--- SKIP: x\n"}, "没有前缀的原因"},
		{[]string{"\n", "  \n"}, "未写明原因"},
		{nil, "未写明原因"},
	}
	for _, c := range cases {
		if got := skipReason(c.out); got != c.want {
			t.Errorf("skipReason(%q) = %q，期望 %q", c.out, got, c.want)
		}
	}
}

// TestReportRender 验证 Markdown 报告：汇总表、差异表与详情、待办表一个接口一行（只读和改状态合并）、其他跳过表；
// 单元格里的竖线被转义、换行变空格。
func TestReportRender(t *testing.T) {
	rep := Report{Rows: []Row{
		{API: "a", Group: GroupReadonly, Outcome: OutcomeFail, Detail: "第一行 | 带竖线\n第二行"},
		{API: "b", Group: GroupReadonly, Outcome: OutcomePending, Card: "ZLM-60", Detail: "条件 B"},
		{API: "b", Group: GroupMutating, Outcome: OutcomePending, Card: "ZLM-60", Detail: "条件 B"},
		{API: "c", Group: GroupMutating, Outcome: OutcomeSkip, Detail: "没开 ZLM_ALLOW_MUTATE"},
		{API: "e", Group: GroupReadonly, Outcome: OutcomeNever, Detail: "永久不做 ONVIF"},
		{API: "d", Group: GroupReadonly, Outcome: OutcomePass},
	}, Ignored: 2}
	text := rep.Render()
	for _, want := range []string{
		"| 一致 | 1 |", "| 有差异 | 1 |", "| 待实现 | 2 |", "| 永不实现 | 1 |", "| 其他跳过 | 1 |",
		"有 2 行输出不是 go test -json 事件",
		"## 已实现接口的差异（1）", "| a | readonly | 第一行 \\| 带竖线 |", "### a（readonly）",
		"## 未实现接口的待办（1）", "| b | ZLM-60 | 条件 B |",
		"## 永不实现的接口（1）", "| e | readonly | 永久不做 ONVIF |",
		"## 其他跳过的用例（1）", "| c | mutating | 没开 ZLM_ALLOW_MUTATE |",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺少 %q", want)
		}
	}
	if strings.Count(text, "| b | ZLM-60 |") != 1 {
		t.Error("同一个接口的待办只能占一行")
	}
}

// TestReportRender_emptySections 验证没有差异、没有待办、没有跳过时各节写明「没有」。
func TestReportRender_emptySections(t *testing.T) {
	text := Report{Rows: []Row{{API: "a", Group: GroupReadonly, Outcome: OutcomePass}}}.Render()
	for _, want := range []string{"没有差异。", "没有待办。", "## 永不实现的接口（0）\n\n无。", "## 其他跳过的用例（0）\n\n无。"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺少 %q:\n%s", want, text)
		}
	}
}

// TestSummaryAndCell 验证摘要取第一行有内容的文字并截断，单元格转义竖线并合并空白。
func TestSummaryAndCell(t *testing.T) {
	if got := summary("\n  \n  第一行  \n第二行"); got != "第一行" {
		t.Errorf("summary = %q", got)
	}
	long := strings.Repeat("字", maxSummaryChars+5)
	if got := summary(long); !strings.HasSuffix(got, "…") || len([]rune(got)) != maxSummaryChars+1 {
		t.Errorf("超长摘要 = %q（%d 字符）", got, len([]rune(got)))
	}
	if got := cell("a|b\n  c\t d"); got != `a\|b c d` {
		t.Errorf("cell = %q", got)
	}
}
