package repoguard

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	// progressHeading 是路线图里「当前进度」小节的标题行，进度表和两句统计话都写在这一节里。
	progressHeading = "## 当前进度"
	// totalRowName 是进度表最后一行的行名，统计 CHANGELOG 全部清单项。
	totalRowName = "合计"
	// doneSentenceName、starSentenceName 是两句统计话在问题说明里的叫法。
	doneSentenceName = "已勾 X / Y"
	starSentenceName = "★ 的项为 A / B"
)

var (
	// progressLabelRe 匹配进度表里以里程碑名或「合计」开头的行，第 1 组是行名。
	progressLabelRe = regexp.MustCompile(`^\|\s*(M\d|合计)\s*\|`)
	// progressRowRe 匹配写法正确的进度行，如 `| M0 | 67 / 69 |`，第 2、3 组是已勾数和总数。
	progressRowRe = regexp.MustCompile(`^\|\s*(M\d|合计)\s*\|\s*(\d+)\s*/\s*(\d+)\s*\|\s*$`)
	// doneSentenceRe 匹配统计话里的「已勾 112 / 333」，已勾后面必须直接跟数字，表头的「已勾 / 总数」不算。
	doneSentenceRe = regexp.MustCompile(`已勾 (\d+) / (\d+)`)
	// starSentenceRe 匹配统计话里的「★ 的项为 18 / 59」。
	starSentenceRe = regexp.MustCompile(`★ 的项为 (\d+) / (\d+)`)
)

// progress 是一组清单项的「已勾 / 总数」。
type progress struct {
	Done, Total int
}

// String 按路线图里的写法输出，如 `67 / 69`，问题说明里直接用它，方便对照着改。
func (p progress) String() string {
	return fmt.Sprintf("%d / %d", p.Done, p.Total)
}

// add 把一项清单计入统计：总数加一，已勾的再给已勾数加一。
func (p progress) add(done bool) progress {
	p.Total++
	if done {
		p.Done++
	}
	return p
}

// progressCounts 是按 CHANGELOG 实际勾选情况统计出的结果。
type progressCounts struct {
	// Milestones 是各里程碑（M0–M6、M8）的统计；没有清单项的里程碑也有一项，值为零。
	Milestones map[string]progress
	// Total 是 CHANGELOG 全部清单项的统计，包括没有归属里程碑的编号，这样漏归属会让合计和各行对不上。
	Total progress
	// Star 是名字里带 ★ 的项的统计。
	Star progress
}

// row 返回进度表某一行对应的实际统计；行名是「合计」时取合计。
func (c progressCounts) row(name string) progress {
	if name == totalRowName {
		return c.Total
	}
	return c.Milestones[name]
}

// countProgress 按「编号 → 里程碑」把 CHANGELOG 清单分到各里程碑并统计。
// 没有归属的编号只计入合计和 ★，不计入任何里程碑，归属问题由 CheckRoadmap 报。
func countProgress(items []ReadmeItem, owner map[string]string) progressCounts {
	c := progressCounts{Milestones: map[string]progress{}}
	for _, name := range progressRowNames() {
		if name != totalRowName {
			c.Milestones[name] = progress{}
		}
	}
	for _, it := range items {
		c.Total = c.Total.add(it.Done)
		if it.Star {
			c.Star = c.Star.add(it.Done)
		}
		if ms, ok := owner[it.ID]; ok {
			c.Milestones[ms] = c.Milestones[ms].add(it.Done)
		}
	}
	return c
}

// progressRowNames 返回进度表应有的行名，顺序固定：M0–M6、M8，最后是合计。M7 是验收行，不在表里。
func progressRowNames() []string {
	names := slices.DeleteFunc(slices.Clone(roadmapMilestones), func(ms string) bool { return ms == acceptanceMilestone })
	return append(names, totalRowName)
}

// progressSection 取出路线图里「当前进度」小节的内容（标题行之后、下一个二级标题之前）；没有这一节时返回 false。
// 只在这一节里找，别的小节里长得像进度行的内容不会被读进来。
func progressSection(text string) (string, bool) {
	lines := strings.Split(text, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.TrimRight(l, " ") == progressHeading })
	if start < 0 {
		return "", false
	}
	rest := lines[start+1:]
	end := slices.IndexFunc(rest, func(l string) bool { return strings.HasPrefix(l, "## ") })
	if end < 0 {
		end = len(rest)
	}
	return strings.Join(rest[:end], "\n"), true
}

// parseProgress 把两段数字文本变成统计；数字太大放不进 int 时返回 false，调用方按写法不对处理。
func parseProgress(done, total string) (progress, bool) {
	d, errDone := strconv.Atoi(done)
	n, errTotal := strconv.Atoi(total)
	return progress{Done: d, Total: n}, errDone == nil && errTotal == nil
}

// parseProgressRow 读进度表的一行：返回行名、数字、写法是否正确。
// 行首不是里程碑名或「合计」的行不是进度行，返回的行名为空串。
func parseProgressRow(line string) (name string, p progress, ok bool) {
	label := progressLabelRe.FindStringSubmatch(line)
	if label == nil {
		return "", progress{}, false
	}
	m := progressRowRe.FindStringSubmatch(line)
	if m == nil {
		return label[1], progress{}, false
	}
	p, ok = parseProgress(m[2], m[3])
	return label[1], p, ok
}

// parseProgressTable 读「当前进度」小节里的进度表，返回「行名 → 数字」。
// 缺这一节、行写法不对、同一行出现多次、出现表里不该有的行（比如 M7）都会作为问题返回；
// 缺行不在这里报，由和实际统计比对的步骤报。
func parseProgressTable(text string) (map[string]progress, []string) {
	section, found := progressSection(text)
	if !found {
		return nil, []string{"路线图缺少「当前进度」小节"}
	}
	rows := map[string]progress{}
	times := map[string]int{}
	var problems []string
	for line := range strings.SplitSeq(section, "\n") {
		name, p, ok := parseProgressRow(line)
		if name == "" {
			continue
		}
		times[name]++
		if !ok {
			problems = append(problems, fmt.Sprintf("进度表 %s 行写法不对，应为「| %s | 已勾 / 总数 |」: %s", name, name, line))
			continue
		}
		rows[name] = p
	}
	return rows, append(problems, checkProgressRowNames(times)...)
}

// checkProgressRowNames 检查进度表里每个行名恰好出现一次，且都是应有的行名。
func checkProgressRowNames(times map[string]int) []string {
	var problems []string
	allowed := progressRowNames()
	for _, name := range slices.Sorted(maps.Keys(times)) {
		switch {
		case !slices.Contains(allowed, name):
			problems = append(problems, fmt.Sprintf("进度表里 %s 行不该出现（只有 M0–M6、M8 和合计，M7 是验收行不统计）", name))
		case times[name] > 1:
			problems = append(problems, fmt.Sprintf("进度表 %s 出现 %d 次，应恰好 1 次", name, times[name]))
		}
	}
	return problems
}

// compareProgressRows 把进度表读出的行和实际统计逐行比对：缺行、数字不一致都报问题，
// 说明里同时写出路线图写的和 CHANGELOG 实际的，能直接照着改。
func compareProgressRows(rows map[string]progress, want progressCounts) []string {
	var problems []string
	for _, name := range progressRowNames() {
		got, ok := rows[name]
		if !ok {
			problems = append(problems, fmt.Sprintf("进度表缺少 %s 行（或该行写法不对，见上面的问题）", name))
			continue
		}
		if actual := want.row(name); got != actual {
			problems = append(problems, fmt.Sprintf("%s 路线图写 %s，CHANGELOG 实际 %s", name, got, actual))
		}
	}
	return problems
}

// checkProgressSentence 核对「当前进度」小节里的一句统计话：找得到、数字能读出来、和实际一致。
// name 是这句话在问题说明里的叫法，re 的第 1、2 组分别是已勾数和总数。
func checkProgressSentence(section, name string, re *regexp.Regexp, want progress) []string {
	m := re.FindStringSubmatch(section)
	if m == nil {
		return []string{fmt.Sprintf("「当前进度」小节缺少「%s」这句统计话", name)}
	}
	got, ok := parseProgress(m[1], m[2])
	if !ok {
		return []string{fmt.Sprintf("「%s」的数字无法读取: %s", name, m[0])}
	}
	if got != want {
		return []string{fmt.Sprintf("「%s」写 %s，CHANGELOG 实际 %s", name, got, want)}
	}
	return nil
}

// CheckRoadmapProgress 核对 docs/roadmap.md「当前进度」小节的数字与 CHANGELOG 清单实际勾选情况一致：
// 进度表每个里程碑行和合计行、「已勾 X / Y」一句、「★ 的项为 A / B」一句。
// 路线图本身的归属问题（重复、区间写反、里程碑缺失）也一并带出，因为它们会让统计不可信；
// 没有归属的 CHANGELOG 编号由 CheckRoadmap 报，在这里只会表现为合计对不上。
func CheckRoadmapProgress(items []ReadmeItem, roadmapText string) []string {
	owner, problems := ParseRoadmap(roadmapText)
	want := countProgress(items, owner)
	rows, tableProblems := parseProgressTable(roadmapText)
	problems = append(problems, tableProblems...)
	section, ok := progressSection(roadmapText)
	if ok {
		problems = append(problems, compareProgressRows(rows, want)...)
		problems = append(problems, checkProgressSentence(section, doneSentenceName, doneSentenceRe, want.Total)...)
		problems = append(problems, checkProgressSentence(section, starSentenceName, starSentenceRe, want.Star)...)
	}
	slices.Sort(problems)
	return problems
}
