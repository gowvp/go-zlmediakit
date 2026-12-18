package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// cliTimeout 是单次命令行运行的最长时间，超时算用例失败，不当作某个退出码。
	cliTimeout = 30 * time.Second

	// cliWaitDelay 是进程被杀以后等待输出管道关闭的最长时间，防止孙进程占着管道让 Wait 一直不返回。
	cliWaitDelay = 5 * time.Second

	// dockerRunFailureExit 是 docker run 自己出错（比如守护进程拒绝请求）时的退出码，
	// 这时的 stderr 是 docker 的报错，不是 MediaServer 的输出。
	dockerRunFailureExit = 125
)

// CLIResult 保存一次命令行运行的真实结果。
type CLIResult struct {
	ExitCode       int
	Stdout, Stderr []byte
}

// cliRunner 运行一次 MediaServer 命令行：命令行以非零退出码结束不是错误（退出码在结果里），
// 启动失败、超时、被信号终止这类无法得到真实退出码的情况才返回错误。
type cliRunner func(ctx context.Context, args []string) (CLIResult, error)

// runCLIProcess 在 dir 目录下运行 bin，分别收集标准输出和标准错误，并返回真实退出码。
func runCLIProcess(ctx context.Context, bin string, args []string, dir string) (CLIResult, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.WaitDelay = cliWaitDelay
	env, err := coverEnv()
	if err != nil {
		return CLIResult{}, err
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	res := CLIResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return res, fmt.Errorf("运行 %s 超时或被取消: %w\nstdout: %s\nstderr: %s", bin, ctxErr, res.Stdout, res.Stderr)
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		if exitErr.ExitCode() < 0 {
			return res, fmt.Errorf("运行 %s 被信号终止: %w", bin, err)
		}
		res.ExitCode = exitErr.ExitCode()
		return res, nil
	}
	if err != nil {
		return res, fmt.Errorf("运行 %s: %w", bin, err)
	}
	return res, nil
}

// oracleCLIArgs 生成在一次性容器里运行官方 MediaServer 的 docker 参数：容器带测试标签和唯一名字，
// 进程被打断后能按标签或名字清掉。
func oracleCLIArgs(name string, created time.Time, cliArgs []string) []string {
	args := []string{
		"run", "--rm",
		"--name", name,
		"--label", DockerLabelKey + "=" + DockerLabelValue,
		"--label", DockerLabelCreated + "=" + strconv.FormatInt(created.Unix(), 10),
		"--platform", OraclePlatform(),
		OracleImage(),
		"./MediaServer",
	}
	return append(args, cliArgs...)
}

// checkDockerRunResult 识别 docker run 自己出错的情况：退出码 125 时 stderr 是 docker 的报错，
// 不能当成 MediaServer 的输出记进金样。
func checkDockerRunResult(res CLIResult) error {
	if res.ExitCode == dockerRunFailureExit {
		return fmt.Errorf("docker run 失败（退出码 %d）: %s", res.ExitCode, bytes.TrimSpace(res.Stderr))
	}
	return nil
}

// runOracleCLI 在一次性容器里运行官方 MediaServer。容器登记到进程级表，
// 超时或被打断时按名字强制删除，正常结束 --rm 已经删掉了。
func runOracleCLI(ctx context.Context, args []string) (CLIResult, error) {
	name := formatContainerName(os.Getpid(), nextContainerSeq())
	registerContainer(name)
	defer unregisterContainer(name)
	res, err := runCLIProcess(ctx, "docker", oracleCLIArgs(name, time.Now(), args), "")
	if err != nil {
		if rmErr := dockerRemove(name); rmErr != nil {
			err = errors.Join(err, rmErr)
		}
		return res, err
	}
	return res, checkDockerRunResult(res)
}

// newGoCLIRunner 返回运行 Go 版 MediaServer 的函数：二进制由 binPath 在第一次运行时才构建，
// 没有用到命令行的用例不会白白编译；每次运行都在全新的目录里，目录布局和启动服务时一致
// （bin/ 下有 www 与 default.pem，conf/config.ini 是底稿配置），进程的工作目录是 bin/，运行完删除目录。
func newGoCLIRunner(binPath func() string, moduleRoot string) cliRunner {
	return func(ctx context.Context, args []string) (CLIResult, error) {
		root, binDir, confDir, err := createGoRunRoot(moduleRoot)
		if err != nil {
			return CLIResult{}, err
		}
		defer func() {
			_ = os.RemoveAll(root) // 尽力清理：命令行运行结束，删除临时运行目录
		}()
		base, err := LoadBaseConfig(moduleRoot)
		if err != nil {
			return CLIResult{}, err
		}
		cfg := filepath.Join(root, "base-config.ini")
		if err := os.WriteFile(cfg, []byte(base), 0o644); err != nil {
			return CLIResult{}, err
		}
		if err := populateGoRunTree(moduleRoot, binDir, confDir, cfg); err != nil {
			return CLIResult{}, err
		}
		bin := binPath()
		res, err := runCLIProcess(ctx, bin, args, binDir)
		res.Stdout = mapExeDirToOracle(res.Stdout, filepath.Dir(bin)+string(os.PathSeparator))
		return res, err
	}
}

const (
	// oracleExeDir 是官方镜像里 MediaServer 所在的目录，--help 的默认值里会出现它。
	oracleExeDir = "/opt/media/bin/"

	// helpDefaultMarker 和 helpDefaultEnd 圈出 --help 每行默认值和后面对齐空格的位置。
	helpDefaultMarker = "默认:"
	helpDefaultEnd    = "选填"
)

// mapExeDirToOracle 把 Go 版 --help 输出里的可执行文件目录换成官方镜像里的 /opt/media/bin/，
// 并按换完之后最长的默认值重新补对齐空格，这样不依赖测试机上的临时路径就能和金样逐字比对。
// 输出里没有出现 exeDir（比如 -v 的输出、错误提示）时原样返回，其余文字一个字都不改。
func mapExeDirToOracle(stdout []byte, exeDir string) []byte {
	text := string(stdout)
	if !strings.Contains(text, exeDir) {
		return stdout
	}
	lines := strings.Split(strings.ReplaceAll(text, exeDir, oracleExeDir), "\n")
	values := make([]string, len(lines))
	widest := 0
	for i, l := range lines {
		if _, rest, ok := strings.Cut(l, helpDefaultMarker); ok {
			values[i], _, _ = strings.Cut(rest, " ")
			widest = max(widest, len(values[i]))
		}
	}
	for i, l := range lines {
		head, rest, ok := strings.Cut(l, helpDefaultMarker)
		if !ok {
			continue
		}
		_, tail, _ := strings.Cut(rest, helpDefaultEnd)
		lines[i] = head + helpDefaultMarker + values[i] + strings.Repeat(" ", widest-len(values[i])+2) + helpDefaultEnd + tail
	}
	return []byte(strings.Join(lines, "\n"))
}
