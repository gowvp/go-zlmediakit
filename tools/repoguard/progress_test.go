package repoguard

import (
	"strings"
	"testing"
)

// progressRoadmapOK 是一份最小路线图：里程碑表里 M0 用了区间写法，M7 验收行写了编号但不计入归属，
// 「当前进度」小节的数字和 progressItems 给出的清单完全一致。各用例在它的基础上只改一处。
const progressRoadmapOK = `| 里程碑 | 目标 | 编号 |
|---|---|---|
| **M0** a | x | CLI-001–003；CFG-001 |
| **M1** a | x | CFG-002、CFG-003 |
| **M2** a | x | |
| **M3** a | x | |
| **M4** a | x | |
| **M5** a | x | |
| **M6** a | x | |
| **M7** 验收 | x | CLI-001、CFG-001（只做验收） |
| **M8** a | x | CFG-004 |

## 当前进度

按 CHANGELOG 功能清单实时统计（统计日期 2026-12-18：已勾 3 / 7）。M7 是验收行；CHANGELOG 中带 ★ 的项为 1 / 3，供 M7 联调参考。

| 里程碑 | 已勾 / 总数 |
|--------|-------------|
| M0 | 2 / 4 |
| M1 | 1 / 2 |
| M2 | 0 / 0 |
| M3 | 0 / 0 |
| M4 | 0 / 0 |
| M5 | 0 / 0 |
| M6 | 0 / 0 |
| M8 | 0 / 1 |
| 合计 | 3 / 7 |

## 归属规则

| M0 | 9 / 9 |
`

// progressItems 是和 progressRoadmapOK 对得上的 CHANGELOG 清单：
// M0 里 CLI-001（带 ★）和 CLI-002 已勾，M1 里 CFG-002 已勾，带 ★ 的共 CLI-001、CFG-001、CFG-004 三项。
func progressItems() []ReadmeItem {
	return []ReadmeItem{
		{ID: "CLI-001", Done: true, Star: true},
		{ID: "CLI-002", Done: true},
		{ID: "CLI-003"},
		{ID: "CFG-001", Star: true},
		{ID: "CFG-002", Done: true},
		{ID: "CFG-003"},
		{ID: "CFG-004", Star: true},
	}
}

// mutate 把文本里的 old 换成 new，且 old 必须真的存在，防止用例因为改动没生效而误通过。
func mutate(t *testing.T, text, old, replacement string) string {
	t.Helper()
	if !strings.Contains(text, old) {
		t.Fatalf("夹具里找不到要改的片段: %q", old)
	}
	return strings.Replace(text, old, replacement, 1)
}

// TestParseReadme_star 名字里带 ★ 的项（无论已勾还是未勾）才算 ★ 项。
func TestParseReadme_star(t *testing.T) {
	text := "- [ ] CLI-001 -h：帮助 ★\n- [x] CLI-002 守护 ★（测试：`a`）\n- [ ] CLI-003 无星\n- [x] CLI-004 无星（测试：`a`）\n"
	items, problems := ParseReadme(text)
	if len(problems) != 0 || len(items) != 4 {
		t.Fatalf("解析不对: items=%v problems=%v", items, problems)
	}
	for i, want := range []bool{true, true, false, false} {
		if items[i].Star != want {
			t.Errorf("%s 的 Star 应为 %v", items[i].ID, want)
		}
	}
}

// TestCountProgress 区间展开、M7 不计入、已勾与未勾混合时，各里程碑、合计和 ★ 的统计都对。
func TestCountProgress(t *testing.T) {
	owner, problems := ParseRoadmap(progressRoadmapOK)
	if len(problems) != 0 {
		t.Fatalf("夹具路线图本身有问题: %v", problems)
	}
	got := countProgress(progressItems(), owner)
	want := map[string]progress{"M0": {2, 4}, "M1": {1, 2}, "M2": {}, "M8": {0, 1}}
	for ms, w := range want {
		if got.Milestones[ms] != w {
			t.Errorf("%s 应为 %v，实际 %v", ms, w, got.Milestones[ms])
		}
	}
	if _, ok := got.Milestones["M7"]; ok {
		t.Error("M7 是验收行，不应有统计")
	}
	if got.Total != (progress{3, 7}) || got.Star != (progress{1, 3}) {
		t.Errorf("合计应为 3 / 7、★ 应为 1 / 3，实际 %v、%v", got.Total, got.Star)
	}
}

// TestCountProgress_orphan 清单里有、路线图里没有的编号只计入合计，不计入任何里程碑。
func TestCountProgress_orphan(t *testing.T) {
	owner, problems := ParseRoadmap(progressRoadmapOK)
	if len(problems) != 0 {
		t.Fatalf("夹具路线图本身有问题: %v", problems)
	}
	items := append(progressItems(), ReadmeItem{ID: "CFG-009", Done: true, Star: true})
	got := countProgress(items, owner)
	if got.Total != (progress{4, 8}) || got.Star != (progress{2, 4}) {
		t.Fatalf("孤儿编号应进合计和 ★，实际 %v、%v", got.Total, got.Star)
	}
	sum := 0
	for _, p := range got.Milestones {
		sum += p.Total
	}
	if sum != 7 {
		t.Errorf("各里程碑总数之和应仍为 7，实际 %d", sum)
	}
}

// TestParseProgressTable 只读「当前进度」小节里的表，其他小节里长得像进度行的内容不算。
func TestParseProgressTable(t *testing.T) {
	rows, problems := parseProgressTable(progressRoadmapOK)
	if len(problems) != 0 {
		t.Fatalf("合法表不应有问题: %v", problems)
	}
	if len(rows) != 9 || rows["M0"] != (progress{2, 4}) || rows["合计"] != (progress{3, 7}) {
		t.Fatalf("读出的行不对: %v", rows)
	}
}

// TestParseProgressTable_bad 缺小节、行写法不对、重复行都会被报出。
func TestParseProgressTable_bad(t *testing.T) {
	cases := map[string]struct{ text, want string }{
		"缺小节":   {"# 路线图\n\n## 归属规则\n", "缺少「当前进度」小节"},
		"数字不是数": {mutate(t, progressRoadmapOK, "| M0 | 2 / 4 |", "| M0 | 二 / 4 |"), "M0 行写法不对"},
		"缺少斜杠":  {mutate(t, progressRoadmapOK, "| M1 | 1 / 2 |", "| M1 | 1 |"), "M1 行写法不对"},
		"重复行":   {mutate(t, progressRoadmapOK, "| M2 | 0 / 0 |", "| M2 | 0 / 0 |\n| M2 | 0 / 0 |"), "M2 出现 2 次"},
		"多余M7行": {mutate(t, progressRoadmapOK, "| M8 | 0 / 1 |", "| M7 | 0 / 0 |\n| M8 | 0 / 1 |"), "M7 行不该出现"},
		"未知行名":  {mutate(t, progressRoadmapOK, "| M8 | 0 / 1 |", "| M8 | 0 / 1 |\n| M9 | 0 / 0 |"), "M9 行不该出现"},
		"数字过大":  {mutate(t, progressRoadmapOK, "| M0 | 2 / 4 |", "| M0 | 99999999999999999999 / 4 |"), "M0 行写法不对"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, problems := parseProgressTable(c.text)
			mustContain(t, problems, c.want)
		})
	}
}

// TestCheckRoadmapProgress_ok 数字全对时没有任何问题。
func TestCheckRoadmapProgress_ok(t *testing.T) {
	if got := CheckRoadmapProgress(progressItems(), progressRoadmapOK); len(got) != 0 {
		t.Fatalf("数字全对不应有问题: %v", got)
	}
}

// TestCheckRoadmapProgress_wrongRow 某一行写错时，只报这一行，并且写明路线图写的和实际的。
func TestCheckRoadmapProgress_wrongRow(t *testing.T) {
	text := mutate(t, progressRoadmapOK, "| M0 | 2 / 4 |", "| M0 | 1 / 4 |")
	got := CheckRoadmapProgress(progressItems(), text)
	if len(got) != 1 {
		t.Fatalf("应只报 1 个问题，实际: %v", got)
	}
	mustContain(t, got, "M0 路线图写 1 / 4，CHANGELOG 实际 2 / 4")
}

// TestCheckRoadmapProgress_wrongTotal 合计行写错，同样直接报出两边的数字。
func TestCheckRoadmapProgress_wrongTotal(t *testing.T) {
	text := mutate(t, progressRoadmapOK, "| 合计 | 3 / 7 |", "| 合计 | 5 / 333 |")
	got := CheckRoadmapProgress(progressItems(), text)
	mustContain(t, got, "合计 路线图写 5 / 333，CHANGELOG 实际 3 / 7")
}

// TestCheckRoadmapProgress_missingRow 少一行（里程碑行或合计行）时指出缺的是哪一行。
func TestCheckRoadmapProgress_missingRow(t *testing.T) {
	noM1 := mutate(t, progressRoadmapOK, "| M1 | 1 / 2 |\n", "")
	mustContain(t, CheckRoadmapProgress(progressItems(), noM1), "进度表缺少 M1 行")
	noTotal := mutate(t, progressRoadmapOK, "| 合计 | 3 / 7 |\n", "")
	mustContain(t, CheckRoadmapProgress(progressItems(), noTotal), "进度表缺少 合计 行")
}

// TestCheckRoadmapProgress_sentences 「已勾 X / Y」和「★ 的项为 A / B」两句写错或缺失都要报。
func TestCheckRoadmapProgress_sentences(t *testing.T) {
	cases := map[string]struct{ old, repl, want string }{
		"已勾写错":  {"已勾 3 / 7", "已勾 4 / 7", "「已勾 X / Y」写 4 / 7，CHANGELOG 实际 3 / 7"},
		"总数写错":  {"已勾 3 / 7", "已勾 3 / 334", "「已勾 X / Y」写 3 / 334，CHANGELOG 实际 3 / 7"},
		"已勾句缺失": {"已勾 3 / 7", "已勾若干", "缺少「已勾 X / Y」"},
		"星数写错":  {"★ 的项为 1 / 3", "★ 的项为 2 / 3", "「★ 的项为 A / B」写 2 / 3，CHANGELOG 实际 1 / 3"},
		"星句缺失":  {"★ 的项为 1 / 3", "★ 的项见表", "缺少「★ 的项为 A / B」"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got := CheckRoadmapProgress(progressItems(), mutate(t, progressRoadmapOK, c.old, c.repl))
			mustContain(t, got, c.want)
		})
	}
}

// TestCheckRoadmapProgress_staleAfterTick CHANGELOG 新勾了一项而路线图没改时，立刻在 M0 行、合计行和「已勾」句上报出。
func TestCheckRoadmapProgress_staleAfterTick(t *testing.T) {
	items := progressItems()
	items[2].Done = true
	got := CheckRoadmapProgress(items, progressRoadmapOK)
	mustContain(t, got, "M0 路线图写 2 / 4，CHANGELOG 实际 3 / 4")
	mustContain(t, got, "合计 路线图写 3 / 7，CHANGELOG 实际 4 / 7")
	mustContain(t, got, "「已勾 X / Y」写 3 / 7，CHANGELOG 实际 4 / 7")
}

// TestCheckRoadmapProgress_orphans 清单有而路线图没有的编号会让合计对不上；
// 路线图有而清单没有的编号不影响统计，由 CheckRoadmap 单独报，这里不重复。
func TestCheckRoadmapProgress_orphans(t *testing.T) {
	withOrphan := append(progressItems(), ReadmeItem{ID: "CFG-009"})
	mustContain(t, CheckRoadmapProgress(withOrphan, progressRoadmapOK), "合计 路线图写 3 / 7，CHANGELOG 实际 3 / 8")
	extra := mutate(t, progressRoadmapOK, "CFG-004 |", "CFG-004、CFG-099 |")
	if got := CheckRoadmapProgress(progressItems(), extra); len(got) != 0 {
		t.Fatalf("路线图多出的编号不应在进度检查里报: %v", got)
	}
	mustContain(t, CheckRoadmap(progressItems(), extra), "CFG-099 不在 CHANGELOG 清单中")
}

// TestParseProgressTable_sectionAtEnd 「当前进度」是文件最后一节（后面没有别的二级标题），
// 标题行尾带空格时也能读到整张表。
func TestParseProgressTable_sectionAtEnd(t *testing.T) {
	head, _, found := strings.Cut(progressRoadmapOK, "## 归属规则")
	if !found {
		t.Fatal("夹具里找不到「归属规则」小节")
	}
	text := strings.Replace(head, "## 当前进度", "## 当前进度  ", 1)
	rows, problems := parseProgressTable(text)
	if len(problems) != 0 || len(rows) != 9 {
		t.Fatalf("最后一节应能读完整: rows=%v problems=%v", rows, problems)
	}
}

// TestCheckRoadmapProgress_unreadableSentence 统计话里的数字大到放不进 int 时，报「无法读取」而不是当成 0。
func TestCheckRoadmapProgress_unreadableSentence(t *testing.T) {
	text := mutate(t, progressRoadmapOK, "已勾 3 / 7", "已勾 3 / 99999999999999999999")
	mustContain(t, CheckRoadmapProgress(progressItems(), text), "「已勾 X / Y」的数字无法读取")
}

// TestCheckRoadmapProgress_roadmapProblems 路线图归属本身有问题（同一编号归属两个里程碑）时，
// 统计不可信，进度检查把这个问题一并带出。
func TestCheckRoadmapProgress_roadmapProblems(t *testing.T) {
	text := mutate(t, progressRoadmapOK, "| **M2** a | x | |", "| **M2** a | x | CFG-004 |")
	mustContain(t, CheckRoadmapProgress(progressItems(), text), "编号 CFG-004 同时在")
}
