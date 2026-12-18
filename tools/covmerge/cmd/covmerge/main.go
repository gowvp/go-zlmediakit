// covmerge 一步完成「单元测试覆盖 + 进程测试覆盖 + 黑盒覆盖」合并，输出总覆盖率和每个包的覆盖率。
// 默认先清空 tmp/cov 下的四个目录，再跑单元测试、internal/app 进程测试、黑盒用例（ZLM_COVER_DIR），最后合并；
// -skip-run 只合并已有目录。在仓库根目录运行：go run ./tools/covmerge/cmd/covmerge
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/gowvp/go-zlmediakit/tools/covmerge"
)

const (
	// defaultUnitDir、defaultProcDir、defaultBlackboxDir、defaultOutDir 是默认的覆盖数据目录，都在被忽略的 tmp/ 下。
	defaultUnitDir     = "tmp/cov/unit"
	defaultProcDir     = "tmp/cov/proc"
	defaultBlackboxDir = "tmp/cov/bb"
	defaultOutDir      = "tmp/cov/all"

	// exitUsage 是参数不合法的退出码，exitFailure 是运行失败的退出码。
	exitUsage   = 2
	exitFailure = 1

	// unitCoverPkgs 是单元测试统计覆盖率的包范围：被测的业务代码，不含测试工具。
	unitCoverPkgs = "./cmd/...,./internal/..."
)

// main 解析参数并运行，退出码由 run 决定。
func main() {
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "covmerge:", err)
		os.Exit(exitFailure)
	}
	os.Exit(run(os.Args[1:], root, os.Stdout, os.Stderr))
}

// config 是命令行参数解析后的结果。
type config struct {
	unit, proc, blackbox, out string
	skipRun                   bool
}

// parseFlags 解析并校验参数，目录一律转成绝对路径；返回的错误都是参数问题。
func parseFlags(args []string, root string, errOut io.Writer) (config, error) {
	var c config
	fs := flag.NewFlagSet("covmerge", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.StringVar(&c.unit, "unit", filepath.Join(root, defaultUnitDir), "单元测试覆盖数据目录")
	fs.StringVar(&c.proc, "proc", filepath.Join(root, defaultProcDir), "internal/app 进程测试覆盖数据目录")
	fs.StringVar(&c.blackbox, "bb", filepath.Join(root, defaultBlackboxDir), "黑盒覆盖数据目录")
	fs.StringVar(&c.out, "out", filepath.Join(root, defaultOutDir), "合并结果目录")
	fs.BoolVar(&c.skipRun, "skip-run", false, "不跑测试，只合并已有目录")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if fs.NArg() != 0 {
		return config{}, fmt.Errorf("不接受位置参数: %v", fs.Args())
	}
	if c.unit == "" || c.proc == "" || c.blackbox == "" || c.out == "" {
		return config{}, fmt.Errorf("目录参数不能为空")
	}
	return c, nil
}

// mergeInputs 返回参与合并的覆盖数据目录列表，顺序固定便于测试对照。
func mergeInputs(c config) []string {
	return []string{c.unit, c.proc, c.blackbox}
}

// run 是命令的主体：校验目录、（可选地）跑测试、合并、打印报告，返回退出码。
func run(args []string, root string, out, errOut io.Writer) int {
	c, err := parseFlags(args, root, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "covmerge:", err)
		return exitUsage
	}
	dirs := []string{c.out}
	if !c.skipRun {
		dirs = append(dirs, c.unit, c.proc, c.blackbox)
	}
	for _, d := range dirs {
		if err := covmerge.CleanDir(root, d); err != nil {
			fmt.Fprintln(errOut, "covmerge:", err)
			return exitUsage
		}
	}
	ctx := context.Background()
	if !c.skipRun {
		if err := runSteps(testSteps(ctx, root, c, out, errOut)); err != nil {
			fmt.Fprintln(errOut, "covmerge:", err)
			return exitFailure
		}
	}
	res, err := covmerge.Merge(ctx, root, mergeInputs(c), c.out)
	if err != nil {
		fmt.Fprintln(errOut, "covmerge:", err)
		return exitFailure
	}
	report(out, res)
	return 0
}

// step 是一个要依次运行的外部命令及其名字（名字用在报错里）。
type step struct {
	name string
	cmd  *exec.Cmd
}

// testSteps 组装要运行的三条命令：单元测试、internal/app 进程测试、黑盒用例，覆盖数据写入各自目录。
// 进程测试只设 GOCOVERDIR、不用 -test.gocoverdir，避免与子进程覆盖落盘冲突。
func testSteps(ctx context.Context, root string, c config, out, errOut io.Writer) []step {
	unit := exec.CommandContext(ctx, "go", "test", "-count=1", "-cover", "-covermode=atomic", "-coverpkg="+unitCoverPkgs,
		"./cmd/...", "./internal/...", "-args", "-test.gocoverdir="+c.unit)
	proc := exec.CommandContext(ctx, "go", "test", "-count=1", "./internal/app/...")
	proc.Env = append(os.Environ(), "GOCOVERDIR="+c.proc)
	blackbox := exec.CommandContext(ctx, "go", "test", "-count=1", "./conformance/...")
	blackbox.Env = append(os.Environ(), "ZLM_TARGET=go", "ZLM_COVER_DIR="+c.blackbox)
	steps := []step{{"单元测试", unit}, {"进程测试", proc}, {"黑盒用例", blackbox}}
	for _, st := range steps {
		st.cmd.Dir, st.cmd.Stdout, st.cmd.Stderr = root, out, errOut
	}
	return steps
}

// runSteps 按顺序运行命令，遇到第一个失败就停下并返回错误。
func runSteps(steps []step) error {
	for _, st := range steps {
		if err := st.cmd.Run(); err != nil {
			return fmt.Errorf("%s失败: %w", st.name, err)
		}
	}
	return nil
}

// report 打印合并结果：先是提醒，再是每个包的覆盖率，最后是总覆盖率。
func report(w io.Writer, res covmerge.Result) {
	for _, note := range res.Notes {
		fmt.Fprintln(w, "提醒:", note)
	}
	fmt.Fprintln(w, "各包覆盖率:")
	fmt.Fprintln(w, res.PerPackage)
	fmt.Fprintln(w, "总覆盖率:", res.Total)
}
