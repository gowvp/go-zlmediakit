// Package repoguard 放「仓库规则自动检查」用到的纯检查函数：
// 每个函数都是「输入内容 → 问题列表」，不直接读仓库，所以能用内存里的正反样例单独测试。
// 真正对整个仓库跑检查的是同目录的 repoguard_test.go，每次 go test ./... 都会执行。
package repoguard

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	// uncheckedRe 匹配未勾选的清单行：`- [ ] ID 名称`。
	uncheckedRe = regexp.MustCompile("^- \\[ \\] ([A-Z]+-\\d{3}) (\\S.*)$")
	// checkedRe 匹配已勾选的清单行：`- [x] ID 名称（测试：`路径`）`，第 3 组是括号里的全部路径文本。
	checkedRe = regexp.MustCompile("^- \\[x\\] ([A-Z]+-\\d{3}) (\\S.*?)（测试：(.+)）$")
	// testPathRe 取出「测试：」括号里每个用反引号包住的路径。
	testPathRe = regexp.MustCompile("`([^`]+)`")
	// idRangeRe 匹配路线图里的 `CLI-001` 或 `CLI-001–012`（后一种用 en dash，终点只写数字）。
	idRangeRe = regexp.MustCompile(`([A-Z]+)-(\d{3})(?:–(\d{3}))?`)
	// noteRe 匹配编号列里用全角或半角括号包住的说明文字；扫描编号前先去掉它，说明里提到的编号不算归属。
	noteRe = regexp.MustCompile(`（[^）]*）|\([^)]*\)`)
	// milestoneRowRe 匹配路线图表格里里程碑行的开头，如 `| **M0** 基础设施 |`。
	milestoneRowRe = regexp.MustCompile(`^\|\s*\*\*(M\d)\*\*`)
	// forbiddenRe 是文档和 Go 注释里不许出现的口径（AGENTS.md 第 8 节）。
	forbiddenRe = regexp.MustCompile(`移植|转写|转移\s*ZLM|翻译\s*ZLM`)
)

// ruleSentenceMarkers 出现在一行里时，说明这行是在写「禁止这些词」的规则本身，放行。
var ruleSentenceMarkers = []string{"不写「", "不得出现「", "禁用词"}

// roadmapMilestones 是路线图必须恰好各出现一次的里程碑；M7 是验收行，不拥有清单编号。
var roadmapMilestones = []string{"M0", "M1", "M2", "M3", "M4", "M5", "M6", "M7", "M8"}

// acceptanceMilestone 是只做联调验收、不独占清单编号的里程碑。
const acceptanceMilestone = "M7"

// starMark 是 README 清单里标记「owl 当前在用」的符号，写在项名称里。
const starMark = "★"

// ReadmeItem 是 README 功能清单里的一项。
type ReadmeItem struct {
	ID    string
	Done  bool
	Star  bool
	Line  int
	Tests []string
}

// ParseReadme 解析 README 的功能清单。代码块里的内容不算；任何以 `- [` 开头却不符合
// 两种固定格式的行都会作为问题返回，防止格式悄悄漂移后统计失真。
func ParseReadme(text string) ([]ReadmeItem, []string) {
	var items []ReadmeItem
	var problems []string
	inFence := false
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "```") {
			inFence = !inFence
			continue
		}
		if inFence || !strings.HasPrefix(line, "- [") {
			continue
		}
		item, problem := parseReadmeLine(line, i+1)
		if problem != "" {
			problems = append(problems, problem)
			continue
		}
		items = append(items, item)
	}
	return items, problems
}

// parseReadmeLine 解析一行清单；格式不对时返回问题说明。
func parseReadmeLine(line string, no int) (ReadmeItem, string) {
	if m := uncheckedRe.FindStringSubmatch(line); m != nil {
		if strings.Contains(m[2], "（测试：") {
			return ReadmeItem{}, fmt.Sprintf("README:%d %s 没勾选却写了测试路径", no, m[1])
		}
		return ReadmeItem{ID: m[1], Star: strings.Contains(m[2], starMark), Line: no}, ""
	}
	if m := checkedRe.FindStringSubmatch(line); m != nil {
		var tests []string
		for _, p := range testPathRe.FindAllStringSubmatch(m[3], -1) {
			tests = append(tests, p[1])
		}
		if len(tests) == 0 {
			return ReadmeItem{}, fmt.Sprintf("README:%d %s 的「测试：」里没有用反引号包住的路径", no, m[1])
		}
		return ReadmeItem{ID: m[1], Done: true, Star: strings.Contains(m[2], starMark), Line: no, Tests: tests}, ""
	}
	return ReadmeItem{}, fmt.Sprintf("README:%d 清单格式不对，应为「- [ ] ID 名称」或「- [x] ID 名称（测试：`路径`）」: %s", no, line)
}

// CheckReadmeItems 检查清单整体：编号唯一、总数等于 wantTotal、每个已勾选项的测试路径存在。
// exists 由调用方提供，传入相对仓库根的路径，这样内存样例不用真的建文件。
func CheckReadmeItems(items []ReadmeItem, wantTotal int, exists func(path string) bool) []string {
	var problems []string
	seen := map[string]int{}
	for _, it := range items {
		if first, dup := seen[it.ID]; dup {
			problems = append(problems, fmt.Sprintf("README:%d 编号 %s 与第 %d 行重复", it.Line, it.ID, first))
		}
		seen[it.ID] = it.Line
		for _, p := range it.Tests {
			if !exists(p) {
				problems = append(problems, fmt.Sprintf("README:%d %s 的测试路径不存在: %s", it.Line, it.ID, p))
			}
		}
	}
	if len(items) != wantTotal {
		problems = append(problems, fmt.Sprintf("README 清单共 %d 项，应为 %d 项", len(items), wantTotal))
	}
	return problems
}

// ParseRoadmap 解析路线图表格，返回「清单编号 → 里程碑」。每个里程碑行的第 3 列是编号列，
// 支持 `CLI-001–012` 这样的区间写法；括号里的说明文字不算编号。M7 是验收行，它的编号列只做说明，不计入归属。
// 重复归属、区间写反、里程碑缺失或重复都会作为问题返回。
func ParseRoadmap(text string) (map[string]string, []string) {
	owner := map[string]string{}
	var problems []string
	rows := map[string]int{}
	for _, line := range strings.Split(text, "\n") {
		m := milestoneRowRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		ms := m[1]
		rows[ms]++
		cells := strings.Split(line, "|")
		if len(cells) < 4 {
			problems = append(problems, fmt.Sprintf("路线图 %s 行列数不足", ms))
			continue
		}
		if ms == acceptanceMilestone {
			continue
		}
		problems = append(problems, assignOwners(owner, ms, cells[3])...)
	}
	for _, ms := range roadmapMilestones {
		if rows[ms] != 1 {
			problems = append(problems, fmt.Sprintf("路线图里程碑 %s 出现 %d 次，应恰好 1 次", ms, rows[ms]))
		}
	}
	return owner, problems
}

// assignOwners 把一个里程碑编号列里的全部编号登记到 owner（括号里的说明文字先去掉，不算编号）；遇到重复归属或区间写反时返回问题。
func assignOwners(owner map[string]string, ms, cell string) []string {
	var problems []string
	cell = noteRe.ReplaceAllString(cell, " ")
	for _, m := range idRangeRe.FindAllStringSubmatch(cell, -1) {
		from, to, err := rangeBounds(m)
		if err != nil {
			problems = append(problems, fmt.Sprintf("路线图 %s 编号无法解析: %s: %v", ms, m[0], err))
			continue
		}
		if to < from {
			problems = append(problems, fmt.Sprintf("路线图 %s 区间写反: %s", ms, m[0]))
			continue
		}
		for n := from; n <= to; n++ {
			id := fmt.Sprintf("%s-%03d", m[1], n)
			if prev, dup := owner[id]; dup {
				problems = append(problems, fmt.Sprintf("路线图编号 %s 同时在 %s 与 %s", id, prev, ms))
			}
			owner[id] = ms
		}
	}
	return problems
}

// rangeBounds 从 idRangeRe 的一次匹配里取出区间起点和终点；没写终点时终点等于起点。
func rangeBounds(m []string) (from, to int, err error) {
	if from, err = strconv.Atoi(m[2]); err != nil {
		return 0, 0, err
	}
	if m[3] == "" {
		return from, from, nil
	}
	to, err = strconv.Atoi(m[3])
	return from, to, err
}

// CheckRoadmap 核对路线图与 README 清单：每个清单编号恰好落在一个里程碑里，
// 路线图里也不能出现清单里没有的编号。
func CheckRoadmap(items []ReadmeItem, roadmapText string) []string {
	owner, problems := ParseRoadmap(roadmapText)
	ids := map[string]bool{}
	for _, it := range items {
		ids[it.ID] = true
		if _, ok := owner[it.ID]; !ok {
			problems = append(problems, fmt.Sprintf("清单编号 %s 没有归属任何里程碑", it.ID))
		}
	}
	for id, ms := range owner {
		if !ids[id] {
			problems = append(problems, fmt.Sprintf("路线图 %s 里的编号 %s 不在 README 清单中", ms, id))
		}
	}
	slices.Sort(problems)
	return problems
}

// CheckForbiddenWords 逐行检查文本里的禁用口径；写规则本身的句子（含 ruleSentenceMarkers）放行。
// name 只用来写进问题说明。
func CheckForbiddenWords(name, text string) []string {
	var problems []string
	for i, line := range strings.Split(text, "\n") {
		if word := forbiddenWord(line); word != "" {
			problems = append(problems, fmt.Sprintf("%s:%d 出现禁用口径「%s」", name, i+1, word))
		}
	}
	return problems
}

// forbiddenWord 返回一行里出现的禁用口径；没有，或这行是在写规则本身时返回空串。
func forbiddenWord(line string) string {
	word := forbiddenRe.FindString(line)
	if word == "" || slices.ContainsFunc(ruleSentenceMarkers, func(m string) bool { return strings.Contains(line, m) }) {
		return ""
	}
	return word
}

// CheckGoComments 只检查 Go 源码里的注释（不看字符串和标识符）是否含禁用口径。
func CheckGoComments(name string, src []byte) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, group := range f.Comments {
		for _, c := range group.List {
			for i, line := range strings.Split(c.Text, "\n") {
				if word := forbiddenWord(line); word != "" {
					problems = append(problems, fmt.Sprintf("%s:%d 注释里出现禁用口径「%s」", name, fset.Position(c.Pos()).Line+i, word))
				}
			}
		}
	}
	return problems, nil
}

// CheckLicense 核对 LICENSE 内容的 sha256 与期望值一致，防止许可证被改动。
func CheckLicense(data []byte, wantSHA256 string) []string {
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != wantSHA256 {
		return []string{fmt.Sprintf("LICENSE 的 sha256 是 %s，应为 %s", got, wantSHA256)}
	}
	return nil
}

// FindNotice 在 root 下找名字以 NOTICE 开头（不分大小写）的文件，仓库不允许有它。
// 遍历时跳过 .git 和 tmp。
func FindNotice(root string) ([]string, error) {
	var found []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && (d.Name() == ".git" || d.Name() == "tmp") {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasPrefix(strings.ToUpper(d.Name()), "NOTICE") {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			found = append(found, filepath.ToSlash(rel))
		}
		return nil
	})
	return found, err
}

// RepoRoot 从当前目录向上找含 go.mod 的目录，即仓库根。
func RepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("从当前目录向上没有找到 go.mod")
		}
		dir = parent
	}
}
