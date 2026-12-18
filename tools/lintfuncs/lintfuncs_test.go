package lintfuncs

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// want 是期望的一条问题：文件名（只写基本名）、行号和规则名。
type want struct {
	file string
	line int
	rule string
}

// summarize 把问题列表压成「基本文件名 + 行号 + 规则」，方便和期望值逐项比对。
func summarize(fs []Finding) []want {
	out := make([]want, 0, len(fs))
	for _, f := range fs {
		out = append(out, want{file: filepath.Base(f.File), line: f.Line, rule: f.Rule})
	}
	return out
}

// TestCheckPaths_badFixtures 对「必须报错」的夹具逐文件核对：每个违规样例都要被报出，
// 而且文件、行号、规则都对；刚好 41 行的函数是长度的边界违规样例。
func TestCheckPaths_badFixtures(t *testing.T) {
	cases := []struct {
		name string
		path string
		want []want
	}{
		{"缺注释与非中文注释", "testdata/bad/missing_comment.go", []want{
			{"missing_comment.go", 5, RuleMissingComment},
			{"missing_comment.go", 8, RuleMissingComment},
			{"missing_comment.go", 10, RuleMissingComment},
		}},
		{"测试文件同样要注释", "testdata/bad/nocomment_test.go", []want{
			{"nocomment_test.go", 5, RuleMissingComment},
		}},
		{"函数超过 40 行（41 行边界）与空原因", "testdata/bad/long_func.go", []want{
			{"long_func.go", 4, RuleFuncTooLong},
			{"long_func.go", 48, RuleFuncTooLong},
		}},
		{"用下划线丢弃调用结果", "testdata/bad/discard_error.go", []want{
			{"discard_error.go", 10, RuleDiscardError},
			{"discard_error.go", 11, RuleDiscardError},
			{"discard_error.go", 13, RuleDiscardError},
			{"discard_error.go", 14, RuleDiscardError},
			{"discard_error.go", 15, RuleDiscardError},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := CheckPaths(c.path)
			if err != nil {
				t.Fatalf("CheckPaths 出错: %v", err)
			}
			if !slices.Equal(summarize(got), c.want) {
				t.Fatalf("问题列表不符\n got: %v\nwant: %v", summarize(got), c.want)
			}
		})
	}
}

// TestCheckPaths_goodFixtures 对「必须放行」的夹具核对：刚好 40 行、带原因的超长、
// 带原因的尽力清理、非 error 返回值、非调用赋值都不能被报。
func TestCheckPaths_goodFixtures(t *testing.T) {
	got, err := CheckPaths("testdata/good")
	if err != nil {
		t.Fatalf("CheckPaths 出错: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("放行夹具不应有问题，实际: %v", got)
	}
}

// TestFinding_String 核对输出格式固定为「文件:行 规则 说明」。
func TestFinding_String(t *testing.T) {
	f := Finding{File: "a/b.go", Line: 7, Rule: RuleFuncTooLong, Message: "函数 F 共 41 行"}
	if got, want := f.String(), "a/b.go:7 func-too-long 函数 F 共 41 行"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

// TestCheckSource_syntaxError 语法错误必须作为错误返回，不能当成「没有问题」。
func TestCheckSource_syntaxError(t *testing.T) {
	if _, err := CheckSource("x.go", []byte("package x\nfunc (")); err == nil {
		t.Fatal("语法错误应返回 error")
	}
}

// TestCheckSource_trailingMarkerNeedsReason 行尾标记必须带非空原因；
// 原因写在全角冒号之后，空白不算原因。
func TestCheckSource_trailingMarkerNeedsReason(t *testing.T) {
	src := "package x\n\n// F 是测试函数。\nfunc F(f interface{ Close() error }) {\n\t_ = f.Close() // 尽力清理：   \n}\n"
	got, err := CheckSource("x.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Rule != RuleDiscardError || got[0].Line != 5 {
		t.Fatalf("只有空白的原因应报 discard-error，实际: %v", got)
	}
}

// TestCheckPaths_skipsDirsDuringWalk 遍历目录时 testdata、tmp、.git 里的文件不检查；
// 但直接把其中的目录当作根传入时要检查（夹具测试依赖这一点）。
func TestCheckPaths_skipsDirsDuringWalk(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"testdata", "tmp", ".git", "pkg"} {
		dir := filepath.Join(root, d)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		bad := "package x\n\nfunc NoDoc() {}\n"
		if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := CheckPaths(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !strings.Contains(filepath.ToSlash(got[0].File), "/pkg/x.go") {
		t.Fatalf("只应报 pkg/x.go，实际: %v", got)
	}
	got, err = CheckPaths(filepath.Join(root, "testdata"))
	if err != nil || len(got) != 1 {
		t.Fatalf("直接传入 testdata 目录应被检查，got=%v err=%v", got, err)
	}
}

// TestCheckPaths_missingPath 路径不存在要返回错误，防止拼错目录时静默通过。
func TestCheckPaths_missingPath(t *testing.T) {
	if _, err := CheckPaths("testdata/not-exist"); err == nil {
		t.Fatal("不存在的路径应返回 error")
	}
}
