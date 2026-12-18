package repoguard

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	// fixtureGoMod 是夹具小模块的 go.mod；用较低的语言版本，任何新工具链都能编。
	fixtureGoMod = "module example.com/fixture\n\ngo 1.21\n"
	// fixtureDoc 保证夹具包在每个平台上都有至少一个 Go 文件，否则 windows 上会报「所有文件都被排除」。
	fixtureDoc = "// Package fixture 是交叉编译检查的夹具。\npackage fixture\n"
	// badUnixFile 复现 ZLM-95：unix 文件直接用标准库 syscall 的 SO_REUSEPORT，
	// 而标准库在 linux/386、linux/amd64、linux/arm 上没有导出这个常量。
	badUnixFile = `//go:build linux || darwin

package fixture

import "syscall"

// ReusePort 返回套接字选项号。
func ReusePort() int { return syscall.SO_REUSEPORT }
`
	// goodUnixFile 只用所有类 Unix 平台都有的常量，每个目标平台都能编过。
	goodUnixFile = `//go:build linux || darwin

package fixture

import "syscall"

// ReuseAddr 返回套接字选项号。
func ReuseAddr() int { return syscall.SO_REUSEADDR }
`
)

// writeFiles 在 dir 下按「相对路径 → 内容」写出一批文件，需要的子目录一并创建。
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// writeFixture 写出一个夹具小模块（go.mod、doc.go 和一个 unix 文件），返回它的目录。
func writeFixture(t *testing.T, unixFile string) string {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"go.mod": fixtureGoMod, "doc.go": fixtureDoc, "reuse_unix.go": unixFile})
	return dir
}

// TestCrossBuild_badFixture 复现 ZLM-95 的写法：在 linux/amd64 上必须被判失败并指出具体原因，
// 在 darwin/arm64 上（标准库有这个常量）则正常通过，证明检查是按目标平台判断的。
func TestCrossBuild_badFixture(t *testing.T) {
	dir := writeFixture(t, badUnixFile)
	problems, err := CrossBuild(dir, CrossTarget{"linux", "amd64"}, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(problems, func(s string) bool { return strings.Contains(s, "undefined: syscall.SO_REUSEPORT") }) {
		t.Fatalf("linux/amd64 应当报出 undefined: syscall.SO_REUSEPORT，实际: %q", problems)
	}
	problems, err = CrossBuild(dir, CrossTarget{"darwin", "arm64"}, "./...")
	if err != nil || len(problems) != 0 {
		t.Fatalf("darwin/arm64 应当通过，实际: %q, %v", problems, err)
	}
}

// TestCrossBuild_goodFixture 正常的夹具在每个交付平台都通过；连跑两次结果一致（检查没有副作用）。
func TestCrossBuild_goodFixture(t *testing.T) {
	dir := writeFixture(t, goodUnixFile)
	for range 2 {
		for _, target := range DeliveryTargets {
			problems, err := CrossBuild(dir, target, "./...")
			if err != nil || len(problems) != 0 {
				t.Fatalf("%s 应当通过，实际: %q, %v", target, problems, err)
			}
		}
	}
}

// TestCrossBuild_noPatterns 没给包模式时要报错，不能当成「没有问题」。
func TestCrossBuild_noPatterns(t *testing.T) {
	problems, err := CrossBuild(t.TempDir(), CrossTarget{"linux", "amd64"})
	if err == nil || problems != nil {
		t.Fatalf("没有包模式应当返回错误，实际: %q, %v", problems, err)
	}
}

// TestCrossBuild_noGoBinary 找不到 go 命令时要返回错误，不能因为没跑起来就当成构建通过。
func TestCrossBuild_noGoBinary(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	problems, err := CrossBuild(t.TempDir(), CrossTarget{"linux", "amd64"}, "./...")
	if err == nil || problems != nil {
		t.Fatalf("找不到 go 命令应当返回错误，实际: %q, %v", problems, err)
	}
}

// TestCrossBuild_missingDir 构建目录不存在时要返回错误，而不是问题行。
func TestCrossBuild_missingDir(t *testing.T) {
	problems, err := CrossBuild(filepath.Join(t.TempDir(), "不存在"), CrossTarget{"linux", "amd64"}, "./...")
	if err == nil || problems != nil {
		t.Fatalf("目录不存在应当返回错误，实际: %q, %v", problems, err)
	}
}

// TestBuildProblems_emptyOutput 构建失败但输出为空时，要把退出错误本身当问题，不能返回空列表（会被当成通过）。
func TestBuildProblems_emptyOutput(t *testing.T) {
	problems := buildProblems("\r\n  \n", os.ErrClosed)
	if len(problems) != 1 || !strings.Contains(problems[0], os.ErrClosed.Error()) {
		t.Fatalf("空输出应当产生一条带错误原因的问题，实际: %q", problems)
	}
	problems = buildProblems("# pkg\r\na.go:1:1: bad\r\n\r\n", os.ErrClosed)
	if !slices.Equal(problems, []string{"# pkg", "a.go:1:1: bad"}) {
		t.Fatalf("应当去掉回车和空行，实际: %q", problems)
	}
}

// TestPackagePatterns_basic 含 Go 文件的一级目录各出一个模式，根目录有 Go 文件时多一个 "."，顺序固定。
func TestPackagePatterns_basic(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"main.go":             "package main\n",
		"cmd/app/main.go":     "package main\n",
		"internal/x/x.go":     "package x\n",
		"tools/deep/a/b/c.go": "package c\n",
	})
	got, err := PackagePatterns(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".", "./cmd/...", "./internal/...", "./tools/..."}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestPackagePatterns_skips tmp、testdata、.git、隐藏目录、下划线目录，以及只有非 Go 文件或只有 testdata 里有 Go 文件的目录，都不进模式。
func TestPackagePatterns_skips(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"internal/x/x.go":    "package x\n",
		"tmp/junk/j.go":      "package junk\n",
		"testdata/f/f.go":    "package f\n",
		".git/hooks/h.go":    "package h\n",
		".hidden/h/h.go":     "package h\n",
		"_ignored/i/i.go":    "package i\n",
		"docs/readme.md":     "文档\n",
		"data/testdata/z.go": "package z\n",
		"data/.cache/c.go":   "package c\n",
		"data/_old/o.go":     "package o\n",
		"README.md":          "说明\n",
	})
	got, err := PackagePatterns(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"./internal/..."}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestPackagePatterns_missingRoot 根目录不存在时要返回错误。
func TestPackagePatterns_missingRoot(t *testing.T) {
	if got, err := PackagePatterns(filepath.Join(t.TempDir(), "不存在")); err == nil || got != nil {
		t.Fatalf("根目录不存在应当返回错误，实际: %q, %v", got, err)
	}
}
