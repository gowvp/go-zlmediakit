package repoguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// roadmapSample 是一份最小的路线图：M7 验收行里写了编号，但不计入归属。
const roadmapSample = `| 里程碑 | 目标 | 编号 |
|---|---|---|
| **M0** a | x | CLI-001–002；CFG-001 |
| **M1** a | x | CFG-002 |
| **M2** a | x | |
| **M3** a | x | |
| **M4** a | x | |
| **M5** a | x | |
| **M6** a | x | |
| **M7** 验收 | x | CLI-001、CFG-001（只做验收） |
| **M8** a | x | |
`

// ids 把编号字符串列表变成 README 清单项，供路线图检查用。
func ids(list ...string) []ReadmeItem {
	var out []ReadmeItem
	for _, id := range list {
		out = append(out, ReadmeItem{ID: id})
	}
	return out
}

// mustContain 断言问题列表里至少有一条包含 want。
func mustContain(t *testing.T, problems []string, want string) {
	t.Helper()
	for _, p := range problems {
		if strings.Contains(p, want) {
			return
		}
	}
	t.Fatalf("期望出现含 %q 的问题，实际: %v", want, problems)
}

// TestParseReadme 核对两种合法格式、代码块跳过，以及各种格式漂移都会被报出。
func TestParseReadme(t *testing.T) {
	good := "- [ ] CLI-001 -h：帮助\n- [x] CLI-002 守护（测试：`a/b_test.go`、`c`）\n```\n- [ ] 代码块里的不算\n```\n"
	items, problems := ParseReadme(good)
	if len(problems) != 0 || len(items) != 2 || !items[1].Done || len(items[1].Tests) != 2 {
		t.Fatalf("合法样例解析不对: items=%v problems=%v", items, problems)
	}
	bad := map[string]string{
		"大写 X":       "- [X] CLI-001 名称（测试：`a`）\n",
		"编号位数不对":     "- [ ] CLI-1 名称\n",
		"勾选却没路径":     "- [x] CLI-001 名称\n",
		"路径没反引号":     "- [x] CLI-001 名称（测试：a/b）\n",
		"未勾选却写路径":    "- [ ] CLI-001 名称（测试：`a`）\n",
		"缺名称":        "- [ ] CLI-001\n",
		"不是清单格式的方括号": "- [ ]CLI-001 名称\n",
	}
	for name, text := range bad {
		if _, problems := ParseReadme(text); len(problems) != 1 {
			t.Errorf("%s: 应报 1 个问题，实际 %v", name, problems)
		}
	}
}

// TestCheckReadmeItems 核对重复编号、总数不对和测试路径不存在三类问题。
func TestCheckReadmeItems(t *testing.T) {
	items := []ReadmeItem{
		{ID: "CLI-001", Line: 3},
		{ID: "CLI-001", Line: 4},
		{ID: "CLI-002", Line: 5, Done: true, Tests: []string{"nope/x_test.go"}},
	}
	problems := CheckReadmeItems(items, 4, func(string) bool { return false })
	mustContain(t, problems, "CLI-001 与第 3 行重复")
	mustContain(t, problems, "测试路径不存在: nope/x_test.go")
	mustContain(t, problems, "共 3 项，应为 4 项")
	if got := CheckReadmeItems(ids("A-001", "A-002"), 2, func(string) bool { return true }); len(got) != 0 {
		t.Fatalf("合法清单不应有问题: %v", got)
	}
}

// TestCheckRoadmap 核对路线图：合法样例通过；漏编号、多余编号、重复归属、区间写反、
// 里程碑缺失各报一类问题；M7 行里的编号不算归属。
func TestCheckRoadmap(t *testing.T) {
	if got := CheckRoadmap(ids("CLI-001", "CLI-002", "CFG-001", "CFG-002"), roadmapSample); len(got) != 0 {
		t.Fatalf("合法路线图不应有问题: %v", got)
	}
	mustContain(t, CheckRoadmap(ids("CLI-001", "CLI-002", "CFG-001", "CFG-002", "API-001"), roadmapSample), "API-001 没有归属")
	mustContain(t, CheckRoadmap(ids("CLI-001", "CLI-002", "CFG-001"), roadmapSample), "CFG-002 不在 README 清单中")
	dup := strings.Replace(roadmapSample, "| CFG-002 |", "| CFG-002、CFG-001 |", 1)
	mustContain(t, CheckRoadmap(ids("CLI-001", "CLI-002", "CFG-001", "CFG-002"), dup), "CFG-001 同时在 M0 与 M1")
	rev := strings.Replace(roadmapSample, "CLI-001–002", "CLI-002–001", 1)
	mustContain(t, CheckRoadmap(ids("CLI-001", "CLI-002", "CFG-001", "CFG-002"), rev), "区间写反")
	noM6 := strings.Replace(roadmapSample, "| **M6** a | x | |\n", "", 1)
	mustContain(t, CheckRoadmap(ids("CLI-001", "CLI-002", "CFG-001", "CFG-002"), noM6), "M6 出现 0 次")
}

// TestParseRoadmap_notes 编号列里括号（全角或半角）包住的说明文字不算编号：
// 说明里提到的编号不会被登记成当前里程碑的归属，括号里的区间样式文字也不会被展开；
// 括号没有闭合时不吞掉后面的编号。
func TestParseRoadmap_notes(t *testing.T) {
	cases := map[string]string{
		"全角括号":   "CFG-002（沿用 CFG-001 的做法）",
		"半角括号":   "CFG-002 (see CFG-001)",
		"括号里是区间": "CFG-002（覆盖 CLI-001–002）",
		"括号在中间":  "CFG-002（说明 CFG-001）；CFG-003",
	}
	for name, cell := range cases {
		t.Run(name, func(t *testing.T) {
			text := strings.Replace(roadmapSample, "| CFG-002 |", "| "+cell+" |", 1)
			owner, problems := ParseRoadmap(text)
			if len(problems) != 0 {
				t.Fatalf("括号里的编号不应造成问题: %v", problems)
			}
			if owner["CFG-001"] != "M0" || owner["CLI-001"] != "M0" || owner["CLI-002"] != "M0" || owner["CFG-002"] != "M1" {
				t.Fatalf("归属不对: %v", owner)
			}
		})
	}
	unclosed := strings.Replace(roadmapSample, "| CFG-002 |", "| CFG-002（说明；CFG-003 |", 1)
	owner, problems := ParseRoadmap(unclosed)
	if len(problems) != 0 || owner["CFG-003"] != "M1" {
		t.Errorf("括号没闭合时不应吞掉后面的编号: owner=%v problems=%v", owner, problems)
	}
	dup := strings.Replace(roadmapSample, "| CFG-002 |", "| CFG-002、CFG-001 |", 1)
	if _, problems := ParseRoadmap(dup); len(problems) == 0 {
		t.Error("对照组：不带括号的同样写法应报重复归属，否则上面的用例没有说服力")
	}
}

// TestCheckForbiddenWords 核对禁用口径被报出，写规则本身的句子放行。
func TestCheckForbiddenWords(t *testing.T) {
	for _, bad := range []string{"这是移植来的", "做一次转写", "转移 ZLM 的逻辑", "翻译ZLM 代码"} {
		if got := CheckForbiddenWords("x.md", bad); len(got) != 1 {
			t.Errorf("%q 应报 1 条，实际 %v", bad, got)
		}
	}
	for _, ok := range []string{"文档一律用「实现××功能」的口径，不写「移植」「转写」", "实现 HTTP 服务"} {
		if got := CheckForbiddenWords("x.md", ok); len(got) != 0 {
			t.Errorf("%q 应放行，实际 %v", ok, got)
		}
	}
}

// TestCheckGoComments 只检查注释：注释里的禁用口径要报出行号，字符串里的不管。
func TestCheckGoComments(t *testing.T) {
	src := "package x\n\n// F 说明。\n// 这里写了移植。\nfunc F() string { return \"移植\" }\n"
	got, err := CheckGoComments("x.go", []byte(src))
	if err != nil || len(got) != 1 || !strings.HasPrefix(got[0], "x.go:4 ") {
		t.Fatalf("got=%v err=%v", got, err)
	}
	if _, err := CheckGoComments("x.go", []byte("package x\nfunc (")); err == nil {
		t.Fatal("语法错误应返回 error")
	}
}

// TestCheckLicense 核对 sha256 对得上放行、对不上报错。
func TestCheckLicense(t *testing.T) {
	const abcSHA = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got := CheckLicense([]byte("abc"), abcSHA); len(got) != 0 {
		t.Fatalf("应通过: %v", got)
	}
	if got := CheckLicense([]byte("abd"), abcSHA); len(got) != 1 {
		t.Fatalf("应报错: %v", got)
	}
}

// TestFindNotice 核对 NOTICE 文件（不分大小写、含子目录）会被找出，tmp 与 .git 里的不算。
func TestFindNotice(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"NOTICE", "sub/notice.md", "tmp/NOTICE", ".git/NOTICE", "sub/other.txt"} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := FindNotice(root)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "NOTICE,sub/notice.md" {
		t.Fatalf("got %v", got)
	}
}
