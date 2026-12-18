// Package covmerge 把单元测试和黑盒测试各自产生的覆盖数据合并成一份，输出总覆盖率和每个包的覆盖率。
// 只调用 Go 自带的 go tool covdata 与 go tool cover，不引入第三方库。
package covmerge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// metaPrefix 是覆盖数据目录里元数据文件的前缀；目录里有它才说明有进程写出过覆盖数据。
const metaPrefix = "covmeta."

// tmpDirName 是仓库里放临时文件的目录名；CleanDir 只允许清理它下面的目录。
const tmpDirName = "tmp"

// Result 是一次合并的结果。
type Result struct {
	Total      string   // 总语句覆盖率，如 "83.3%"
	PerPackage string   // go tool covdata percent 的原文：每个包一行
	Notes      []string // 需要提醒的事，比如某个输入目录没有覆盖数据而被跳过
}

// HasCoverData 判断目录里有没有覆盖数据；目录不存在或读不出来都算没有。
func HasCoverData(dir string) bool {
	matches, err := filepath.Glob(filepath.Join(dir, metaPrefix+"*"))
	return err == nil && len(matches) > 0
}

// ParseTotal 从 go tool cover -func 的输出里取最后的 total 行的百分比。
func ParseTotal(coverFunc string) (string, error) {
	lines := strings.Split(strings.TrimSpace(coverFunc), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if !strings.HasPrefix(lines[i], "total:") {
			continue
		}
		fields := strings.Fields(lines[i])
		if last := fields[len(fields)-1]; strings.HasSuffix(last, "%") {
			return last, nil
		}
		break
	}
	return "", fmt.Errorf("go tool cover -func 的输出里找不到总覆盖率:\n%s", coverFunc)
}

// CleanDir 清空 root/tmp 下的目录 dir（不存在就创建）。dir 必须在 root/tmp 里面，
// 不能是 tmp 本身或别处，防止参数写错时清掉不该清的目录。
func CleanDir(root, dir string) error {
	if dir == "" {
		return errors.New("目录不能为空")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	absTmp, err := filepath.Abs(filepath.Join(root, tmpDirName))
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(absTmp, absDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("目录 %q 不在 %s 里面，拒绝清理", dir, absTmp)
	}
	if err := os.RemoveAll(absDir); err != nil {
		return err
	}
	return os.MkdirAll(absDir, 0o755)
}

// goTool 在 workDir 下运行 go 命令并返回标准输出；失败时错误里带上标准错误。
func goTool(ctx context.Context, workDir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = workDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String(), nil
}

// Merge 把 inputs 里有覆盖数据的目录合并到 out，返回总覆盖率和每个包的覆盖率。
// 没有数据的输入目录被跳过并写进 Notes；全都没有数据时返回错误，不给出假数字。
// workDir 是仓库根目录：go tool cover -func 要在模块里才能找到源文件。
func Merge(ctx context.Context, workDir string, inputs []string, out string) (Result, error) {
	var res Result
	var usable []string
	for _, dir := range inputs {
		if HasCoverData(dir) {
			usable = append(usable, dir)
			continue
		}
		res.Notes = append(res.Notes, fmt.Sprintf("%s 没有覆盖数据，已跳过", dir))
	}
	if len(usable) == 0 {
		return Result{}, fmt.Errorf("所有输入目录都没有覆盖数据: %v", inputs)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return Result{}, err
	}
	if _, err := goTool(ctx, workDir, "tool", "covdata", "merge", "-i="+strings.Join(usable, ","), "-o="+out); err != nil {
		return Result{}, err
	}
	percent, err := goTool(ctx, workDir, "tool", "covdata", "percent", "-i="+out)
	if err != nil {
		return Result{}, err
	}
	res.PerPackage = strings.TrimSpace(percent)
	total, err := totalOf(ctx, workDir, out)
	if err != nil {
		return Result{}, err
	}
	res.Total = total
	return res, nil
}

// totalOf 把合并后的数据转成文本格式，再用 go tool cover -func 算出总覆盖率。
func totalOf(ctx context.Context, workDir, dir string) (string, error) {
	textFile := filepath.Join(dir, "coverage.txt")
	if _, err := goTool(ctx, workDir, "tool", "covdata", "textfmt", "-i="+dir, "-o="+textFile); err != nil {
		return "", err
	}
	funcs, err := goTool(ctx, workDir, "tool", "cover", "-func="+textFile)
	if err != nil {
		return "", err
	}
	return ParseTotal(funcs)
}
