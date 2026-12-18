package repoguard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// crossBuildTimeout 是单个目标平台构建的时间上限。冷缓存时要把全部依赖按目标平台重新编译，要留足时间；
// 超时说明环境出了问题，不是代码问题。
const crossBuildTimeout = 10 * time.Minute

// buildSkipDirs 是找包时跳过的一级目录：tmp 里是各任务的临时草稿，可能有编不过的半成品包，
// testdata 里是测试夹具，.git 是版本库内部文件。
var buildSkipDirs = []string{".git", "tmp", "testdata"}

// CrossTarget 是交叉编译的一个目标平台。
type CrossTarget struct {
	GOOS   string
	GOARCH string
}

// String 返回「操作系统/架构」形式的名字，用作子测试名和报错前缀。
func (c CrossTarget) String() string { return c.GOOS + "/" + c.GOARCH }

// DeliveryTargets 是交付前必须都能构建通过的平台（AGENTS.md 第 7 节）：
// 官方镜像对应的 linux/amd64 和 linux/arm64，再加 windows 和 macOS（Intel、Apple 芯片）。
var DeliveryTargets = []CrossTarget{
	{"linux", "amd64"},
	{"linux", "arm64"},
	{"windows", "amd64"},
	{"darwin", "arm64"},
	{"darwin", "amd64"},
}

// CrossBuild 在 dir 目录里用 CGO_ENABLED=0 为 target 构建 patterns 指定的包，返回编译器报出的问题行；
// 全部通过时返回 nil。go build 一次编译多个包时只编译不链接，所以不会留下可执行文件；
// 如果只构建一个 main 包，go 会在 dir 里生成可执行文件，所以调用方要传多个包的模式（或非 main 包）。
// 编译器报错是「检查结果」，用返回的问题行表达；go 命令本身跑不起来、超时才返回 error。
func CrossBuild(dir string, target CrossTarget, patterns ...string) ([]string, error) {
	if len(patterns) == 0 {
		return nil, errors.New("没有要构建的包")
	}
	ctx, cancel := context.WithTimeout(context.Background(), crossBuildTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", append([]string{"build"}, patterns...)...)
	cmd.Dir = dir
	// 重复的环境变量以最后一个为准，所以追加在后面就能覆盖当前进程的设置。
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+target.GOOS, "GOARCH="+target.GOARCH)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil, nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("%s 构建超过 %s", target, crossBuildTimeout)
	}
	if _, ok := errors.AsType[*exec.ExitError](err); !ok {
		return nil, fmt.Errorf("运行 go build 失败: %w", err)
	}
	return buildProblems(string(out), err), nil
}

// buildProblems 把 go build 的输出拆成问题行；输出是空的（不该发生）时用退出错误本身当问题，
// 保证构建失败不会被当成通过。
func buildProblems(out string, exitErr error) []string {
	var lines []string
	for line := range strings.SplitSeq(out, "\n") {
		if line = strings.TrimRight(line, "\r"); strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "go build 失败但没有输出: "+exitErr.Error())
	}
	return lines
}

// PackagePatterns 返回 root 下需要构建的包模式：每个含 Go 文件的一级目录对应一个 ./目录/...，
// 根目录自己有 Go 文件时再加一个 "."。不用 ./... 是为了避开 tmp/ 里的半成品包。
func PackagePatterns(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var patterns []string
	rootHasGo := false
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() {
			rootHasGo = rootHasGo || strings.HasSuffix(name, ".go")
			continue
		}
		if skipBuildDir(name) {
			continue
		}
		has, err := hasGoFiles(filepath.Join(root, name))
		if err != nil {
			return nil, err
		}
		if has {
			patterns = append(patterns, "./"+name+"/...")
		}
	}
	if rootHasGo {
		patterns = append([]string{"."}, patterns...)
	}
	return patterns, nil
}

// skipBuildDir 判断一级目录是否不参与构建：构建跳过表里的目录，以及以 . 或 _ 开头的目录（go 工具也会忽略它们）。
func skipBuildDir(name string) bool {
	return slices.Contains(buildSkipDirs, name) || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

// hasGoFiles 判断目录树里有没有 Go 源文件；testdata 和以 . 或 _ 开头的子目录不算，go 工具不会把它们当包。
func hasGoFiles(dir string) (bool, error) {
	found := false
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != dir && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found, err
}
