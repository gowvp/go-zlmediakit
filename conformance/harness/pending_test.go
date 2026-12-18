package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// stubFatal 是 stubTB.Fatalf 抛出的哨兵值：真实的 testing.T 在 Fatalf 之后会终止当前协程，桩用 panic 模拟。
type stubFatal struct{ msg string }

// stubTB 是 TB 接口的测试桩，记录被调用的 Skip 和 Fatalf。
type stubTB struct {
	skipped bool
	skipMsg string
}

// Helper 满足 TB 接口，测试桩无需实现。
func (s *stubTB) Helper() {}

// Fatalf 用 panic(stubFatal) 模拟测试致命失败，由 runPending 接住。
func (s *stubTB) Fatalf(format string, args ...any) {
	panic(stubFatal{msg: fmt.Sprintf(format, args...)})
}

// Skip 记录跳过的原因。
func (s *stubTB) Skip(args ...any) {
	s.skipped = true
	s.skipMsg = fmt.Sprint(args...)
}

// pendingOutcome 是一次 PendingGo 调用的结果：被跳过（带原因）、或者致命失败（带信息）、或者什么都没发生。
type pendingOutcome struct {
	skipped   bool
	skipMsg   string
	fataled   bool
	fatalText string
}

// runPending 用测试桩调用 PendingGo 并收集结果。
func runPending(card, removeWhen string) (out pendingOutcome) {
	stub := &stubTB{}
	defer func() {
		out.skipped, out.skipMsg = stub.skipped, stub.skipMsg
		if r := recover(); r != nil {
			f, ok := r.(stubFatal)
			if !ok {
				panic(r)
			}
			out.fataled, out.fatalText = true, f.msg
		}
	}()
	PendingGo(stub, card, removeWhen)
	return out
}

// TestPendingGo_skipsOnGoTarget 在 go 目标下跳过，原因里写明卡片编号和去掉标记的条件。
func TestPendingGo_skipsOnGoTarget(t *testing.T) {
	t.Setenv("ZLM_TARGET", "go")
	got := runPending("ZLM-57", "实现 getApiList 后删除本行")
	if !got.skipped || got.fataled || got.skipMsg != "Go 版待实现 (ZLM-57): 实现 getApiList 后删除本行" {
		t.Fatalf("%+v", got)
	}
}

// TestPendingGo_oracleTargetDoesNothing 对官方版运行时既不跳过也不失败，用例照常执行。
func TestPendingGo_oracleTargetDoesNothing(t *testing.T) {
	t.Setenv("ZLM_TARGET", "oracle")
	if got := runPending("ZLM-57", "测试"); got != (pendingOutcome{}) {
		t.Fatalf("%+v", got)
	}
}

// TestPendingGo_unknownTargetFails 目标环境变量写错时失败，不会悄悄当成 go。
func TestPendingGo_unknownTargetFails(t *testing.T) {
	t.Setenv("ZLM_TARGET", "bogus")
	got := runPending("ZLM-57", "测试")
	if !got.fataled || got.skipped || got.fatalText != `未知的 ZLM_TARGET="bogus"（允许 go、oracle、attach 或 dual）` {
		t.Fatalf("%+v", got)
	}
}

// TestPendingGo_attachAndDualRun 指向外部地址（attach、dual）时不跳过：地址是使用者明确指定的，
// 里面跑的可能是官方版，也可能是已经实现的 Go 版。
func TestPendingGo_attachAndDualRun(t *testing.T) {
	for _, target := range []string{"attach", "dual"} {
		t.Setenv("ZLM_TARGET", target)
		if got := runPending("ZLM-57", "测试"); got.skipped || got.fataled {
			t.Fatalf("%s: %+v", target, got)
		}
	}
}

// TestPendingGo_validatesArguments 卡片编号和条件不合法时致命失败（而且不会被当成“待实现”跳过），
// 合法的边界值通过。条件的上限按字符数算：200 个汉字合法，201 个汉字不合法。
func TestPendingGo_validatesArguments(t *testing.T) {
	t.Setenv("ZLM_TARGET", "go")
	cases := []struct {
		name, card, when, wantFatal string
	}{
		{"卡号是零", "ZLM-0", "x", `卡片编号 "ZLM-0" 不合法，必须形如 ZLM-12`},
		{"卡号前导零", "ZLM-01", "x", `卡片编号 "ZLM-01" 不合法，必须形如 ZLM-12`},
		{"卡号小写", "zlm-1", "x", `卡片编号 "zlm-1" 不合法，必须形如 ZLM-12`},
		{"卡号没有数字", "ZLM-", "x", `卡片编号 "ZLM-" 不合法，必须形如 ZLM-12`},
		{"卡号带空格", "ZLM-1 ", "x", `卡片编号 "ZLM-1 " 不合法，必须形如 ZLM-12`},
		{"卡号为空", "", "x", `卡片编号 "" 不合法，必须形如 ZLM-12`},
		{"条件为空", "ZLM-5", "", "去掉标记的条件不能为空"},
		{"条件全是空白", "ZLM-5", " \t\n", "去掉标记的条件不能为空"},
		{"条件201个汉字", "ZLM-5", strings.Repeat("字", 201), "去掉标记的条件有 201 个字符，超过 200 个字符的上限"},
		{"条件201个英文字符", "ZLM-5", strings.Repeat("a", 201), "去掉标记的条件有 201 个字符，超过 200 个字符的上限"},
	}
	for _, tc := range cases {
		got := runPending(tc.card, tc.when)
		if !got.fataled || got.skipped || got.fatalText != "PendingGo 参数不合法: "+tc.wantFatal {
			t.Fatalf("%s: %+v", tc.name, got)
		}
	}
	for _, when := range []string{strings.Repeat("字", 200), strings.Repeat("a", 200), "x"} {
		if got := runPending("ZLM-5", when); got.fataled || !got.skipped {
			t.Fatalf("合法条件（%d 字节）应当被跳过: %+v", len(when), got)
		}
	}
}

// TestCompareCard 卡片编号按数字大小比较：ZLM-9 在 ZLM-10 之前；超出整数范围的编号也能比较。
func TestCompareCard(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"ZLM-9", "ZLM-10", -1},
		{"ZLM-10", "ZLM-9", 1},
		{"ZLM-12", "ZLM-12", 0},
		{"ZLM-12", "ZLM-13", -1},
		{"ZLM-99999999999999999999", "ZLM-100000000000000000000", -1},
	}
	for _, tc := range cases {
		if got := compareCard(tc.a, tc.b); got != tc.want {
			t.Fatalf("compareCard(%s, %s)=%d，期望 %d", tc.a, tc.b, got, tc.want)
		}
	}
}

// writeModuleFiles 在临时模块根目录下写出若干文件（键是相对路径，值是内容），返回根目录。
func writeModuleFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, text := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// scanSample 是静态扫描用的样例源码：合法调用（含卡号 9 与 10 的排序、同卡号跨文件）、各种不合规调用、
// 以及不该被扫描到的写法（包内直接调用、别的函数、非测试文件）。
var scanSample = map[string]string{
	"conformance/b_test.go": `package conformance

func TestB(t *testing.T) {
	harness.PendingGo(t, "ZLM-10", "实现 B 后删除")
	harness.PendingGo(t, "ZLM-9", "实现 A 后删除")
	harness.PendingGo(t, "ZLM-0", "卡号不合法")
	harness.PendingGo(t, "ZLM-5", "")
	harness.PendingGo(t, card, "不是字面量")
	harness.PendingGo(t, "ZLM-5" + "0", "拼接也不是字面量")
	harness.PendingGo(t, "ZLM-6")
	harness.PendingGo(t, "ZLM-6", "多余参数", "x")
	PendingGo(t, "ZLM-0", "包内直接调用不扫描")
	other.NotPending(t, "ZLM-0", "")
}
`,
	"conformance/sub/a_test.go": `package sub

func TestA(t *testing.T) {
	harness.PendingGo(t, "ZLM-9", "同一张卡在另一个文件")
}
`,
	"conformance/helper.go": `package conformance

func helper() { harness.PendingGo(nil, "ZLM-0", "") }
`,
	"other/c_test.go": `package other

func TestC() { harness.PendingGo(nil, "ZLM-0", "") }
`,
}

// TestListPendingGoCalls_scansAndValidates 静态扫描：只看 conformance 下的 _test.go；
// 合法调用按卡号数字大小、文件、行号排序；不合规的调用逐条带文件行号记入 bad，不会被当成合法调用。
func TestListPendingGoCalls_scansAndValidates(t *testing.T) {
	root := writeModuleFiles(t, scanSample)
	calls, bad, err := ListPendingGoCalls(root)
	if err != nil {
		t.Fatal(err)
	}
	wantCalls := []PendingCall{
		{File: "conformance/b_test.go", Line: 5, Card: "ZLM-9", RemoveWhen: "实现 A 后删除"},
		{File: "conformance/sub/a_test.go", Line: 4, Card: "ZLM-9", RemoveWhen: "同一张卡在另一个文件"},
		{File: "conformance/b_test.go", Line: 4, Card: "ZLM-10", RemoveWhen: "实现 B 后删除"},
	}
	if !slices.Equal(calls, wantCalls) {
		t.Fatalf("合法调用\n实际 %+v\n期望 %+v", calls, wantCalls)
	}
	wantBad := []string{
		`conformance/b_test.go:6: 卡片编号 "ZLM-0" 不合法，必须形如 ZLM-12`,
		`conformance/b_test.go:7: 去掉标记的条件不能为空`,
		`conformance/b_test.go:8: 卡片编号和条件必须是字符串字面量`,
		`conformance/b_test.go:9: 卡片编号和条件必须是字符串字面量`,
		`conformance/b_test.go:10: PendingGo 需要 3 个参数（t、卡片编号、条件），实际 2 个`,
		`conformance/b_test.go:11: PendingGo 需要 3 个参数（t、卡片编号、条件），实际 4 个`,
	}
	if !slices.Equal(bad, wantBad) {
		t.Fatalf("格式错误\n实际 %q\n期望 %q", bad, wantBad)
	}
}

// TestListPendingGoCalls_overlongCondition 条件超过 200 个字符的调用记入 bad，文字里写明实际字符数。
func TestListPendingGoCalls_overlongCondition(t *testing.T) {
	src := "package conformance\n\nfunc TestX() { harness.PendingGo(t, \"ZLM-7\", \"" + strings.Repeat("字", 201) + "\") }\n"
	root := writeModuleFiles(t, map[string]string{"conformance/x_test.go": src})
	calls, bad, err := ListPendingGoCalls(root)
	if err != nil || len(calls) != 0 {
		t.Fatalf("%v %v", calls, err)
	}
	want := "conformance/x_test.go:3: 去掉标记的条件有 201 个字符，超过 200 个字符的上限"
	if len(bad) != 1 || bad[0] != want {
		t.Fatalf("%q", bad)
	}
}

// TestListPendingGoCalls_errors 根目录为空、目录不存在、源文件有语法错误时返回错误，不会返回“没有待实现项”。
func TestListPendingGoCalls_errors(t *testing.T) {
	if _, _, err := ListPendingGoCalls(""); err == nil {
		t.Fatalf("空根目录应当报错")
	}
	if _, _, err := ListPendingGoCalls(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatalf("没有 conformance 目录应当报错")
	}
	root := writeModuleFiles(t, map[string]string{"conformance/broken_test.go": "package conformance\n\nfunc {"})
	if _, _, err := ListPendingGoCalls(root); err == nil || !strings.Contains(err.Error(), "broken_test.go") {
		t.Fatalf("语法错误应当报错并带文件名: %v", err)
	}
}

// TestListPendingGoCalls_realRepo 扫描真实仓库：没有格式错误，每个调用点的文件真实存在、行号为正，
// 并且整体按卡片编号的数字大小有序。
func TestListPendingGoCalls_realRepo(t *testing.T) {
	root := ModuleRoot(t)
	calls, bad, err := ListPendingGoCalls(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) != 0 {
		t.Fatal(bad)
	}
	for i, c := range calls {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(c.File))); err != nil || c.Line <= 0 {
			t.Fatalf("调用点 %+v 的文件或行号不对: %v", c, err)
		}
		if i > 0 && compareCard(calls[i-1].Card, c.Card) > 0 {
			t.Fatalf("卡号顺序不对: %v", calls)
		}
	}
}
