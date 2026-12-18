package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRun_badArgs 参数不合法时返回退出码 2 并说明原因。
func TestRun_badArgs(t *testing.T) {
	cases := [][]string{
		{"-没有这个参数"},
		{"-skip-run", "-out", "/etc"},
		{"-skip-run", "-unit", ""},
		{"多余的位置参数"},
	}
	for _, args := range cases {
		var out, errOut bytes.Buffer
		if code := run(args, t.TempDir(), &out, &errOut); code != 2 {
			t.Errorf("%v: 退出码 %d，输出 %q %q", args, code, out.String(), errOut.String())
		}
	}
}

// moduleRoot 返回仓库根目录（本测试所在目录往上四级）。
func moduleRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// TestRun_skipRunMergesExisting -skip-run 只合并已有目录：输出总覆盖率和分包明细，并提示没有数据的目录。
func TestRun_skipRunMergesExisting(t *testing.T) {
	root := moduleRoot(t)
	bin := filepath.Join(t.TempDir(), "tiny")
	build := exec.Command("go", "build", "-cover", "-covermode=atomic", "-o", bin, "./tools/covmerge/testdata/tiny")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("构建 tiny: %v\n%s", err, out)
	}
	unit, empty := t.TempDir(), t.TempDir()
	cmd := exec.Command(bin, "a")
	cmd.Env = append(os.Environ(), "GOCOVERDIR="+unit)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("运行 tiny: %v\n%s", err, out)
	}
	merged := filepath.Join(root, "tmp", "cov", "covmerge-test-out")
	t.Cleanup(func() {
		_ = os.RemoveAll(merged) // 尽力清理：测试产生的合并目录在被忽略的 tmp/ 下
	})
	var out, errOut bytes.Buffer
	args := []string{"-skip-run", "-unit", unit, "-bb", empty, "-out", merged}
	if code := run(args, root, &out, &errOut); code != 0 {
		t.Fatalf("退出码 %d: %s %s", code, out.String(), errOut.String())
	}
	text := out.String()
	for _, must := range []string{"总覆盖率:", "各包覆盖率:", "covmerge/testdata/tiny", "没有覆盖数据"} {
		if !strings.Contains(text, must) {
			t.Errorf("输出缺少 %q:\n%s", must, text)
		}
	}
}

// TestTestSteps 单元测试和黑盒用例两条命令的参数、工作目录和环境变量符合约定。
func TestTestSteps(t *testing.T) {
	c := config{unit: "/u", blackbox: "/b", out: "/o"}
	var out, errOut bytes.Buffer
	steps := testSteps(context.Background(), "/root", c, &out, &errOut)
	if len(steps) != 2 || steps[0].name != "单元测试" || steps[1].name != "黑盒用例" {
		t.Fatalf("步骤不对: %+v", steps)
	}
	unit, blackbox := steps[0].cmd, steps[1].cmd
	args := strings.Join(unit.Args, " ")
	for _, must := range []string{"-cover", "-covermode=atomic", "-coverpkg=./cmd/...,./internal/...", "-test.gocoverdir=/u"} {
		if !strings.Contains(args, must) {
			t.Errorf("单元测试命令缺少 %q: %s", must, args)
		}
	}
	if unit.Dir != "/root" || blackbox.Dir != "/root" {
		t.Errorf("工作目录: %q %q", unit.Dir, blackbox.Dir)
	}
	env := strings.Join(blackbox.Env, "\n")
	if !strings.Contains(env, "ZLM_TARGET=go") || !strings.Contains(env, "ZLM_COVER_DIR=/b") {
		t.Errorf("黑盒环境变量缺少开关")
	}
}

// TestRunSteps 全部成功返回 nil；某一步失败就停下，错误里带步骤名，后面的步骤不再运行。
func TestRunSteps(t *testing.T) {
	ok := exec.Command("go", "version")
	if err := runSteps([]step{{"甲", ok}}); err != nil {
		t.Fatal(err)
	}
	later := exec.Command("go", "version")
	err := runSteps([]step{{"乙", exec.Command("go", "tool", "没有这个工具")}, {"丙", later}})
	if err == nil || !strings.Contains(err.Error(), "乙失败") {
		t.Fatalf("err=%v", err)
	}
	if later.ProcessState != nil {
		t.Fatal("失败之后不应再运行后面的步骤")
	}
}

// TestParseFlags_defaults 默认目录在仓库 tmp/cov 下，参数合法时不返回错误。
func TestParseFlags_defaults(t *testing.T) {
	c, err := parseFlags(nil, "/repo", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.unit != filepath.Join("/repo", "tmp/cov/unit") || c.blackbox != filepath.Join("/repo", "tmp/cov/bb") || c.out != filepath.Join("/repo", "tmp/cov/all") || c.skipRun {
		t.Fatalf("%+v", c)
	}
}
