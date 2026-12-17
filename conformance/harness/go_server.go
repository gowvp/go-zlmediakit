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

// buildMediaServerOnce 在本进程内只构建一次 MediaServer 二进制到 tmp 目录。
func buildMediaServerOnce(t *testing.T, moduleRoot string) string {
	t.Helper()
	goBuildOnce.Do(func() {
		dir := filepath.Join(moduleRoot, "tmp", "conformance-build")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			goBuildErr = err
			return
		}
		out := filepath.Join(dir, exeNameFor(runtime.GOOS, "MediaServer"))
		cmd := exec.Command("go", "build", "-o", out, "./cmd/MediaServer")
		cmd.Dir = moduleRoot
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		goBuildErr = cmd.Run()
		if goBuildErr != nil {
			goBuildErr = fmt.Errorf("%w: %s", goBuildErr, stderr.String())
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
func startGoServer(t *testing.T, moduleRoot string, ports Ports, cfgPath string) (Server, error) {
	t.Helper()
	bin := buildMediaServerOnce(t, moduleRoot)
	root, binDir, confDir, err := createGoRunRoot(moduleRoot)
	if err != nil {
		return nil, err
	}
	if err := populateGoRunTree(moduleRoot, binDir, confDir, cfgPath); err != nil {
		rmErr := os.RemoveAll(root) // 尽力清理：准备运行目录失败
		return nil, errors.Join(err, rmErr)
	}
	return launchGoServerProcess(bin, ports, root, binDir, confDir)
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

// launchGoServerProcess 启动 MediaServer 子进程并登记退出监视。
func launchGoServerProcess(bin string, ports Ports, root, binDir, confDir string) (Server, error) {
	logPath := filepath.Join(binDir, "log", "server.log")
	logf, err := os.Create(logPath)
	if err != nil {
		rmErr := os.RemoveAll(root) // 尽力清理：日志文件创建失败
		return nil, errors.Join(err, rmErr)
	}
	cmd := exec.Command(bin,
		"-t", fmt.Sprintf("%d", ConformanceThreadCount),
		"-s", "default.pem",
		"-c", "../conf/config.ini",
		"-l", "0",
	)
	cmd.Dir = binDir
	cmd.Stdout = logf
	cmd.Stderr = logf
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		closeErr := logf.Close()
		rmErr := os.RemoveAll(root) // 尽力清理：进程启动失败
		return nil, errors.Join(err, closeErr, rmErr)
	}
	srv := &goServer{
		ports: ports, secret: ConformanceSecret,
		httpBase: fmt.Sprintf("http://127.0.0.1:%d", ports.HTTP),
		workDir:  binDir, cfgPath: filepath.Join(confDir, "config.ini"),
		cmd: cmd, root: root, logPath: logPath, done: done,
	}
	go srv.watchProcess()
	return srv, nil
}

// watchProcess 等待子进程结束并记录退出错误，供 Alive 重复查询。
func (g *goServer) watchProcess() {
	err := g.cmd.Wait()
	g.exitMu.Lock()
	g.waitErr = err
	g.waitDone = true
	g.exitMu.Unlock()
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
		if err := g.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			joined = errors.Join(joined, err)
		}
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

// CopyFrom 从服务运行目录拷贝文件到宿主路径。远端路径按官方镜像里的布局写成 /opt/media/ 下的绝对路径，
// 文件不存在时返回包着 ErrRemoteNotExist 的错误。
func (g *goServer) CopyFrom(ctx context.Context, remotePath, localPath string) error {
	src, err := mapRemotePath(g.root, remotePath)
	if err != nil {
		return err
	}
	if err := copyFile(src, localPath); err != nil {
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
