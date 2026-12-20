package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// envCoverDir 是黑盒覆盖率开关：设成目录路径，就用 -cover 构建 Go 版进程并把覆盖数据写进这个目录。
	envCoverDir = "ZLM_COVER_DIR"

	// coverExitWait 是开了覆盖率收集时，Close 发出中断信号后等进程正常退出的最长时间，超时才强杀。
	coverExitWait = 10 * time.Second
)

// goServer 是测试台启动的 Go 版 MediaServer 子进程。
type goServer struct {
	ports     Ports
	secret    string
	httpBase  string
	workDir   string
	cfgPath   string
	cmd       *exec.Cmd
	root      string
	logPath   string
	done      chan error
	exited    chan struct{} // 子进程结束后被关闭，供 terminate 等待
	coverDir  string        // 非空表示开了覆盖率收集：Close 先让进程正常退出，覆盖数据才会写出
	coverWait time.Duration // 开了覆盖率收集时等进程正常退出的上限，默认 coverExitWait
	closeOnce sync.Once
	exitMu    sync.Mutex
	waitErr   error
	waitDone  bool
}

var (
	goBuildOnce  sync.Once
	goBuildErr   error
	goBinaryPath string
)

// exeNameFor 按目标 GOOS 决定可执行文件名，Windows 需要 .exe 后缀。
func exeNameFor(goos, name string) string {
	if goos == "windows" {
		return name + ".exe"
	}
	return name
}

// goBinaryName 返回构建出的 MediaServer 文件名；覆盖率构建用另一个名字，避免和普通构建互相覆盖。
func goBinaryName(goos string, cover bool) string {
	name := "MediaServer"
	if cover {
		name += "-cover"
	}
	return exeNameFor(goos, name)
}

// coverDirFromEnv 读取 ZLM_COVER_DIR：空值表示关闭，其余转成绝对路径（相对路径以测试进程的工作目录为准）。
func coverDirFromEnv() (string, error) {
	v := strings.TrimSpace(os.Getenv(envCoverDir))
	if v == "" {
		return "", nil
	}
	abs, err := filepath.Abs(v)
	if err != nil {
		return "", fmt.Errorf("%s=%q: %w", envCoverDir, v, err)
	}
	return abs, nil
}

// coverEnv 返回运行 Go 版进程要用的环境变量：开了覆盖率收集时在继承的环境里加上 GOCOVERDIR（目录不存在就创建），
// 否则返回 nil，表示子进程直接继承当前环境。
func coverEnv() ([]string, error) {
	dir, err := coverDirFromEnv()
	if err != nil || dir == "" {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return append(os.Environ(), "GOCOVERDIR="+dir), nil
}

// buildGoBinary 在 moduleRoot 下把 pkg 构建成 out；cover 为真时带上 -cover -covermode=atomic，
// 让进程运行时按 GOCOVERDIR 写出覆盖数据。失败时错误里带上 go build 的输出。
func buildGoBinary(moduleRoot, pkg, out string, cover bool) error {
	args := []string{"build"}
	if cover {
		args = append(args, "-cover", "-covermode=atomic")
	}
	args = append(args, "-o", out, pkg)
	cmd := exec.Command("go", args...)
	cmd.Dir = moduleRoot
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, stderr.String())
	}
	return nil
}

// buildMediaServerOnce 在本进程内只构建一次 MediaServer 二进制到 tmp 目录；cover 为真时构建带覆盖率的版本。
func buildMediaServerOnce(t *testing.T, moduleRoot string, cover bool) string {
	t.Helper()
	goBuildOnce.Do(func() {
		dir := filepath.Join(moduleRoot, "tmp", "conformance-build")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			goBuildErr = err
			return
		}
		out := filepath.Join(dir, goBinaryName(runtime.GOOS, cover))
		if goBuildErr = buildGoBinary(moduleRoot, "./cmd/MediaServer", out, cover); goBuildErr != nil {
			return
		}
		goBinaryPath = out
	})
	if goBuildErr != nil {
		t.Fatalf("构建 MediaServer: %v", goBuildErr)
	}
	return goBinaryPath
}

// startGoServer 为单次测试创建独立运行目录并启动 Go MediaServer 进程。
func startGoServer(t *testing.T, moduleRoot string, ports Ports, cfgPath string, threads int) (Server, error) {
	t.Helper()
	coverDir, err := coverDirFromEnv()
	if err != nil {
		return nil, err
	}
	bin := buildMediaServerOnce(t, moduleRoot, coverDir != "")
	root, binDir, confDir, err := createGoRunRoot(moduleRoot)
	if err != nil {
		return nil, err
	}
	if err := populateGoRunTree(moduleRoot, binDir, confDir, cfgPath); err != nil {
		rmErr := os.RemoveAll(root) // 尽力清理：准备运行目录失败
		return nil, errors.Join(err, rmErr)
	}
	bin, err = copyBinaryToRunTree(bin, binDir)
	if err != nil {
		rmErr := os.RemoveAll(root) // 尽力清理：复制可执行文件失败
		return nil, errors.Join(err, rmErr)
	}
	srv, err := launchGoServerProcess(ports, goLaunch{bin: bin, root: root, binDir: binDir, confDir: confDir, coverDir: coverDir, threads: threads})
	if err != nil {
		return nil, err
	}
	return srv, nil
}

// createGoRunRoot 在 moduleRoot/tmp 下创建单次测试隔离目录与 bin、conf 子目录。
func createGoRunRoot(moduleRoot string) (root, binDir, confDir string, err error) {
	tmpParent := filepath.Join(moduleRoot, "tmp")
	if err = os.MkdirAll(tmpParent, 0o755); err != nil {
		return "", "", "", err
	}
	root, err = os.MkdirTemp(tmpParent, "conformance-run-")
	if err != nil {
		return "", "", "", err
	}
	binDir = filepath.Join(root, "bin")
	confDir = filepath.Join(root, "conf")
	if err = os.MkdirAll(filepath.Join(binDir, "log"), 0o755); err != nil {
		rmErr := os.RemoveAll(root) // 尽力清理：目录创建失败
		return "", "", "", errors.Join(err, rmErr)
	}
	if err = os.MkdirAll(confDir, 0o755); err != nil {
		rmErr := os.RemoveAll(root) // 尽力清理：目录创建失败
		return "", "", "", errors.Join(err, rmErr)
	}
	return root, binDir, confDir, nil
}

// populateGoRunTree 拷贝 www、证书与合并后的 config 到隔离运行目录。
func populateGoRunTree(moduleRoot, binDir, confDir, cfgPath string) error {
	if err := copyDir(filepath.Join(moduleRoot, "www"), filepath.Join(binDir, "www")); err != nil {
		return err
	}
	if err := copyFile(filepath.Join(moduleRoot, "default.pem"), filepath.Join(binDir, "default.pem")); err != nil {
		return err
	}
	return copyFile(cfgPath, filepath.Join(confDir, "config.ini"))
}

// copyBinaryToRunTree 把可执行文件复制到运行目录的 bin/ 下并返回新路径。
// 官方版里可执行文件就在 bin/，相对路径的网站根目录（./www）以它所在目录为基准，
// 所以 Go 版也要从运行目录里启动，www 才找得到。
func copyBinaryToRunTree(bin, binDir string) (string, error) {
	dst := filepath.Join(binDir, filepath.Base(bin))
	if err := copyFile(bin, dst); err != nil {
		return "", err
	}
	if err := os.Chmod(dst, 0o755); err != nil {
		return "", err
	}
	return dst, nil
}

// goLaunch 是启动 Go 版子进程需要的路径：可执行文件、隔离运行目录、bin 与 conf 子目录，
// 覆盖数据目录（空表示不收集覆盖率），以及 -t 线程数（0 表示用 ConformanceThreadCount）。
type goLaunch struct {
	bin, root, binDir, confDir, coverDir string
	threads                              int
}

// threadCount 返回传给 -t 的线程数：没指定（0 或负数）就用 ConformanceThreadCount。
func (l goLaunch) threadCount() int {
	if l.threads <= 0 {
		return ConformanceThreadCount
	}
	return l.threads
}

// launchGoServerProcess 启动 MediaServer 子进程并登记退出监视；开了覆盖率收集时先创建目录并设置 GOCOVERDIR。
func launchGoServerProcess(ports Ports, l goLaunch) (*goServer, error) {
	if l.coverDir != "" {
		if err := os.MkdirAll(l.coverDir, 0o755); err != nil {
			rmErr := os.RemoveAll(l.root) // 尽力清理：覆盖数据目录创建失败
			return nil, errors.Join(err, rmErr)
		}
	}
	logPath := filepath.Join(l.binDir, "log", "server.log")
	logf, err := os.Create(logPath)
	if err != nil {
		rmErr := os.RemoveAll(l.root) // 尽力清理：日志文件创建失败
		return nil, errors.Join(err, rmErr)
	}
	cmd := exec.Command(l.bin, "-t", fmt.Sprintf("%d", l.threadCount()),
		"-s", "default.pem", "-c", "../conf/config.ini", "-l", "0")
	cmd.Dir = l.binDir
	cmd.Stdout = logf
	cmd.Stderr = logf
	if l.coverDir != "" {
		cmd.Env = append(os.Environ(), "GOCOVERDIR="+l.coverDir)
	}
	if err := cmd.Start(); err != nil {
		closeErr := logf.Close()
		rmErr := os.RemoveAll(l.root) // 尽力清理：进程启动失败
		return nil, errors.Join(err, closeErr, rmErr)
	}
	srv := &goServer{
		ports: ports, secret: ConformanceSecret,
		httpBase: fmt.Sprintf("http://127.0.0.1:%d", ports.HTTP),
		workDir:  l.binDir, cfgPath: filepath.Join(l.confDir, "config.ini"),
		cmd: cmd, root: l.root, logPath: logPath, done: make(chan error, 1), exited: make(chan struct{}),
		coverDir: l.coverDir, coverWait: coverExitWait,
	}
	go srv.watchProcess()
	// 子进程已经继承日志句柄，父进程继续持有会阻止 Windows 删除运行目录。
	if err := logf.Close(); err != nil {
		return nil, errors.Join(err, srv.Close(context.Background()))
	}
	return srv, nil
}

// watchProcess 等待子进程结束并记录退出错误，供 Alive 重复查询。
func (g *goServer) watchProcess() {
	err := g.cmd.Wait()
	g.exitMu.Lock()
	g.waitErr = err
	g.waitDone = true
	g.exitMu.Unlock()
	close(g.exited)
	g.done <- err
}

// Target 返回 Go 版目标标识。
func (g *goServer) Target() Target { return TargetGo }

// Ports 返回本实例占用的宿主机端口块。
func (g *goServer) Ports() Ports { return g.ports }

// Secret 返回注入 config 的 api.secret。
func (g *goServer) Secret() string { return g.secret }

// HTTPBaseURL 返回宿主可访问的 HTTP 根 URL。
func (g *goServer) HTTPBaseURL() string { return g.httpBase }

// WorkDir 返回 MediaServer 进程工作目录。
func (g *goServer) WorkDir() string { return g.workDir }

// ConfigPath 返回运行目录中的 config.ini 路径。
func (g *goServer) ConfigPath() string { return g.cfgPath }

// Logs 读取 server.log 末尾约 300 行文本。
func (g *goServer) Logs() string {
	return tailFileLines(g.logPath, 300)
}

// Alive 非阻塞检查子进程是否已退出。
func (g *goServer) Alive() error {
	g.exitMu.Lock()
	done := g.waitDone
	err := g.waitErr
	g.exitMu.Unlock()
	if !done {
		return nil
	}
	return formatGoExitErr(err)
}

// formatGoExitErr 把 Wait 错误转成可读的生命周期错误。
func formatGoExitErr(err error) error {
	if err == nil {
		return fmt.Errorf("Go MediaServer 已退出，退出码 0")
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return fmt.Errorf("Go MediaServer 已退出，退出码 %d", exitErr.ExitCode())
	}
	return fmt.Errorf("Go MediaServer 已退出: %w", err)
}

// Close 终止子进程、等待退出并删除运行目录；sync.Once 保证幂等，避免 t.Cleanup 与错误路径重复 Kill。
func (g *goServer) Close(ctx context.Context) error {
	var closeErr error
	g.closeOnce.Do(func() {
		closeErr = g.closeOnceBody(ctx)
	})
	return closeErr
}

// closeOnceBody 执行一次 Kill、等待与目录清理，供 Close 的 sync.Once 调用。
func (g *goServer) closeOnceBody(ctx context.Context) error {
	var joined error
	if g.cmd != nil && g.cmd.Process != nil {
		joined = errors.Join(joined, g.terminate())
	}
	select {
	case waitErr := <-g.done:
		joined = errors.Join(joined, normalizeProcessWaitErr(waitErr))
	case <-time.After(GoServerCloseWait):
		joined = errors.Join(joined, fmt.Errorf("等待 Go MediaServer 退出超时"))
	case <-ctx.Done():
		joined = errors.Join(joined, ctx.Err())
	}
	if rmErr := os.RemoveAll(g.root); rmErr != nil {
		joined = errors.Join(joined, rmErr)
	}
	return joined
}

// terminate 停止子进程。开了覆盖率收集时（Windows 除外，它没有可用的中断信号）先发中断信号，
// 等进程正常退出，覆盖数据才会写出；超过 coverWait 还没退出才强杀。没开收集时直接强杀。
func (g *goServer) terminate() error {
	if g.Alive() != nil {
		return nil
	}
	p := g.cmd.Process
	if g.coverDir != "" && runtime.GOOS != "windows" {
		if err := p.Signal(os.Interrupt); err == nil {
			select {
			case <-g.exited:
				return nil
			case <-time.After(g.coverWait):
			}
		}
	}
	if err := p.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

// normalizeProcessWaitErr 子进程被 Kill 或带退出码结束时不算作 Close 失败。
func normalizeProcessWaitErr(waitErr error) error {
	if waitErr == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return nil
	}
	return waitErr
}

// remoteMediaRoot 是官方镜像里 MediaServer 的安装根目录；Go 版的运行目录用同样的 bin、conf 布局，
// 所以以它开头的远端路径可以直接映射到运行目录下。
const remoteMediaRoot = "/opt/media/"

// CopyFrom 从服务运行目录拷贝文件或目录到宿主路径：目录整棵递归复制，和官方版一侧 docker cp 的行为一致，
// 这样用例可以用同一段代码取一路流的切片目录。远端路径按官方镜像里的布局写成 /opt/media/ 下的绝对路径，
// 文件不存在时返回包着 ErrRemoteNotExist 的错误。
func (g *goServer) CopyFrom(ctx context.Context, remotePath, localPath string) error {
	src, err := mapRemotePath(g.root, remotePath)
	if err != nil {
		return err
	}
	copyTree := copyFile
	if info, statErr := os.Stat(src); statErr == nil && info.IsDir() {
		copyTree = copyDir
	}
	if err := copyTree(src, localPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %s", ErrRemoteNotExist, remotePath)
		}
		return err
	}
	return nil
}

// mapRemotePath 把官方镜像里的绝对路径映射成宿主上运行目录里的真实路径：只接受 /opt/media/ 下的路径，
// 其余路径和跳出该目录的路径都拒绝，避免读到运行目录之外的文件。
func mapRemotePath(root, remote string) (string, error) {
	if !strings.HasPrefix(remote, remoteMediaRoot) {
		return "", fmt.Errorf("不支持的远端路径 %q：只接受 %s 下的绝对路径", remote, remoteMediaRoot)
	}
	full := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(remote, remoteMediaRoot)))
	back, err := filepath.Rel(root, full)
	if err != nil || back == ".." || strings.HasPrefix(back, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("远端路径 %q 超出运行目录", remote)
	}
	return full, nil
}

// tailFileLines 读取文件末尾最多 maxLines 行，文件不存在时返回空字符串。
func tailFileLines(path string, maxLines int) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return ""
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

// copyFile 把单个文件从 src 复制到 dst，并合并 Close 错误。
func copyFile(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, in.Close())
	}()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, out.Close())
	}()
	_, copyErr := io.Copy(out, in)
	err = errors.Join(err, copyErr)
	return err
}

// copyDir 递归复制目录树，保持相对路径结构。
func copyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return copyFile(path, target)
	})
}
