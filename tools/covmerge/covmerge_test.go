package covmerge

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// writeFile 在目录里写一个文件，目录不存在就创建。
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestHasCoverData 目录里有 covmeta.* 才算有覆盖数据；目录不存在、空目录、只有无关文件都算没有。
func TestHasCoverData(t *testing.T) {
	root := t.TempDir()
	empty := filepath.Join(root, "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "other")
	writeFile(t, filepath.Join(other, "readme.txt"), "x")
	withMeta := filepath.Join(root, "meta")
	writeFile(t, filepath.Join(withMeta, "covmeta.abc"), "x")
	cases := map[string]bool{filepath.Join(root, "missing"): false, empty: false, other: false, withMeta: true}
	for dir, want := range cases {
		if got := HasCoverData(dir); got != want {
			t.Errorf("HasCoverData(%s) = %v, want %v", dir, got, want)
		}
	}
}

// TestParseTotal 从 go tool cover -func 的输出里取最后的 total 行。
func TestParseTotal(t *testing.T) {
	out := "a/b.go:10:\tF\t100.0%\na/b.go:20:\tG\t0.0%\ntotal:\t\t\t\t(statements)\t83.3%\n"
	if got, err := ParseTotal(out); err != nil || got != "83.3%" {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, bad := range []string{"", "a/b.go:10:\tF\t100.0%\n", "total:\t(statements)\n"} {
		if _, err := ParseTotal(bad); err == nil {
			t.Errorf("%q 应当报错", bad)
		}
	}
}

// TestCleanDir 只允许清理仓库 tmp/ 下的目录：目录里的内容被清空，目录本身保留；tmp 之外、tmp 本身、空路径都拒绝。
func TestCleanDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tmp", "cov", "unit")
	writeFile(t, filepath.Join(dir, "covmeta.x"), "x")
	if err := CleanDir(root, dir); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("应当留下空目录: %v %v", entries, err)
	}
	if err := CleanDir(root, filepath.Join(root, "tmp", "cov", "new")); err != nil {
		t.Fatalf("不存在的目录应被创建: %v", err)
	}
	for _, bad := range []string{"", root, filepath.Join(root, "tmp"), filepath.Join(root, "docs"), filepath.Join(root, "tmp", "..", "docs"), "/"} {
		if err := CleanDir(root, bad); err == nil {
			t.Errorf("CleanDir(%q) 应当拒绝", bad)
		}
	}
}

// buildTiny 用 -cover 构建 testdata/tiny，返回可执行文件路径。
func buildTiny(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "tiny")
	cmd := exec.Command("go", "build", "-cover", "-covermode=atomic", "-o", bin, "./testdata/tiny")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("构建 tiny: %v\n%s", err, out)
	}
	return bin
}

// runTiny 以参数 arg 运行 tiny，覆盖数据写进 dir。
func runTiny(t *testing.T, bin, dir, arg string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, arg)
	cmd.Env = append(os.Environ(), "GOCOVERDIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("运行 tiny: %v\n%s", err, out)
	}
}

// percentValue 把 "83.3%" 转成数字。
func percentValue(t *testing.T, s string) float64 {
	t.Helper()
	v, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestMerge_combinesRuns 两次运行各覆盖一部分，合并后的总数高于任何一次单独的数字，并列出每个包。
func TestMerge_combinesRuns(t *testing.T) {
	bin := buildTiny(t)
	root := t.TempDir()
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	runTiny(t, bin, a, "a")
	runTiny(t, bin, b, "b")
	ctx := context.Background()
	onlyA, err := Merge(ctx, ".", []string{a}, filepath.Join(root, "outA"))
	if err != nil {
		t.Fatal(err)
	}
	both, err := Merge(ctx, ".", []string{a, b}, filepath.Join(root, "outAB"))
	if err != nil {
		t.Fatal(err)
	}
	if percentValue(t, both.Total) <= percentValue(t, onlyA.Total) {
		t.Fatalf("合并后 %s 应高于单次 %s", both.Total, onlyA.Total)
	}
	if !strings.Contains(both.PerPackage, "covmerge/testdata/tiny") || len(both.Notes) != 0 {
		t.Fatalf("分包明细或备注不对: %q %v", both.PerPackage, both.Notes)
	}
}

// TestMerge_skipsInputWithoutData 某个输入目录没有数据时跳过并写进备注，其余照常合并。
func TestMerge_skipsInputWithoutData(t *testing.T) {
	bin := buildTiny(t)
	root := t.TempDir()
	a := filepath.Join(root, "a")
	runTiny(t, bin, a, "a")
	missing := filepath.Join(root, "没有数据")
	res, err := Merge(context.Background(), ".", []string{a, missing}, filepath.Join(root, "out"))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "没有数据") {
		t.Fatalf("备注不对: %v", res.Notes)
	}
}

// TestMerge_noDataAtAll 所有输入都没有数据时报错，不输出假数字。
func TestMerge_noDataAtAll(t *testing.T) {
	root := t.TempDir()
	if _, err := Merge(context.Background(), ".", []string{filepath.Join(root, "x"), filepath.Join(root, "y")}, filepath.Join(root, "out")); err == nil {
		t.Fatal("应当报错")
	}
	if _, err := Merge(context.Background(), ".", nil, filepath.Join(root, "out")); err == nil {
		t.Fatal("没有输入目录应当报错")
	}
}

// TestMerge_corruptData 目录里有 covmeta 文件但内容不是合法的覆盖数据：go 工具报错，错误里带命令和输出，不给总数。
func TestMerge_corruptData(t *testing.T) {
	root := t.TempDir()
	bad := filepath.Join(root, "bad")
	writeFile(t, filepath.Join(bad, "covmeta.broken"), "不是覆盖数据")
	_, err := Merge(context.Background(), ".", []string{bad}, filepath.Join(root, "out"))
	if err == nil || !strings.Contains(err.Error(), "go tool covdata") {
		t.Fatalf("err=%v", err)
	}
}

// TestMerge_outDirIsFile 输出目录的位置被普通文件占着时返回错误。
func TestMerge_outDirIsFile(t *testing.T) {
	bin := buildTiny(t)
	root := t.TempDir()
	a := filepath.Join(root, "a")
	runTiny(t, bin, a, "a")
	blocked := filepath.Join(root, "out")
	writeFile(t, blocked, "占位")
	if _, err := Merge(context.Background(), ".", []string{a}, blocked); err == nil {
		t.Fatal("应当报错")
	}
}
