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
		{"-skip-run", "-proc", ""},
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
	emptyProc := t.TempDir()
	args := []string{"-skip-run", "-unit", unit, "-proc", emptyProc, "-bb", empty, "-out", merged}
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

// TestTestSteps 单元测试、进程测试和黑盒用例三条命令的参数、工作目录和环境变量符合约定。
func TestTestSteps(t *testing.T) {
	c := config{unit: "/u", proc: "/p", blackbox: "/b", out: "/o"}
	var out, errOut bytes.Buffer
	steps := testSteps(context.Background(), "/root", c, &out, &errOut)
	if len(steps) != 3 {
		t.Fatalf("步骤不对: %+v", steps)
	}
	want := []string{"单元测试", "进程测试", "黑盒用例"}
	for i, name := range want {
		if steps[i].name != name {
			t.Errorf("步骤 %d 名字 %q，期望 %q", i, steps[i].name, name)
		}
	}
	unit, proc, blackbox := steps[0].cmd, steps[1].cmd, steps[2].cmd
	unitArgs := strings.Join(unit.Args, " ")
	for _, must := range []string{"-cover", "-covermode=atomic", "-coverpkg=./cmd/...,./internal/...", "-test.gocoverdir=/u"} {
		if !strings.Contains(unitArgs, must) {
			t.Errorf("单元测试命令缺少 %q: %s", must, unitArgs)
		}
	}
	procArgs := strings.Join(proc.Args, " ")
	if !strings.Contains(procArgs, "./internal/app/...") || strings.Contains(procArgs, "-test.gocoverdir") {
		t.Errorf("进程测试命令不应带 test.gocoverdir，且应跑 internal/app: %s", procArgs)
	}
	procEnv := strings.Join(proc.Env, "\n")
	if !strings.Contains(procEnv, "GOCOVERDIR=/p") {
		t.Errorf("进程测试环境变量缺少 GOCOVERDIR: %s", procEnv)
	}
	if unit.Dir != "/root" || proc.Dir != "/root" || blackbox.Dir != "/root" {
		t.Errorf("工作目录: %q %q %q", unit.Dir, proc.Dir, blackbox.Dir)
	}
	env := strings.Join(blackbox.Env, "\n")
	if !strings.Contains(env, "ZLM_TARGET=go") || !strings.Contains(env, "ZLM_COVER_DIR=/b") {
		t.Errorf("黑盒环境变量缺少开关")
	}
}

// TestMergeInputs 合并时固定纳入 unit、proc、黑盒三个目录（有数据的才参与计数）。
func TestMergeInputs(t *testing.T) {
	c := config{unit: "/u", proc: "/p", blackbox: "/b", out: "/o"}
	got := mergeInputs(c)
	want := []string{"/u", "/p", "/b"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("inputs[%d]=%q want %q", i, got[i], want[i])
		}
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
	if c.unit != filepath.Join("/repo", "tmp/cov/unit") ||
		c.proc != filepath.Join("/repo", "tmp/cov/proc") ||
		c.blackbox != filepath.Join("/repo", "tmp/cov/bb") ||
		c.out != filepath.Join("/repo", "tmp/cov/all") || c.skipRun {
		t.Fatalf("%+v", c)
	}
}
