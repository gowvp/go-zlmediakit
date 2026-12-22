package harness

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	oracleImageOnce sync.Once
	oracleImageErr  error
)

// DockerAvailable 判断 docker CLI 是否可用且 daemon 正常。
func DockerAvailable() bool {
	if _, err := exec.LookPath("docker"); err != nil {
		return false
	}
	cmd := exec.Command("docker", "info")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run() == nil
}

// ensureOracleImage 保证本进程内官方镜像已存在，失败会缓存错误供后续复用。
func ensureOracleImage(ctx context.Context) error {
	oracleImageOnce.Do(func() {
		image := OracleImage()
		inspect := exec.CommandContext(ctx, "docker", "image", "inspect", image)
		if inspect.Run() == nil {
			return
		}
		pullCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		pull := exec.CommandContext(pullCtx, "docker", "pull", "--platform", OraclePlatform(), image)
		var stderr bytes.Buffer
		pull.Stderr = &stderr
		if err := pull.Run(); err != nil {
			oracleImageErr = fmt.Errorf("拉取 oracle 镜像: %w: %s", err, stderr.String())
		}
	})
	return oracleImageErr
}

// classifyDockerError 把 docker 端口冲突类 stderr 映射为 ErrPortUnavailable。
func classifyDockerError(op, stderr string, err error) error {
	trim := strings.TrimSpace(stderr)
	lower := strings.ToLower(trim)
	if strings.Contains(lower, "address already in use") ||
		strings.Contains(lower, "port is already allocated") ||
		strings.Contains(lower, "ports are not available") {
		return fmt.Errorf("docker %s: %w: %s", op, ErrPortUnavailable, trim)
	}
	if err != nil {
		return fmt.Errorf("docker %s: %w: %s", op, err, trim)
	}
	return fmt.Errorf("docker %s: %s", op, trim)
}

// dockerRunOptions 组装 create/run 的公共参数。
type dockerRunOptions struct {
	Name    string
	Image   string
	Ports   Ports
	WorkDir string
	Args    []string
}

// dockerCreate 创建容器、复制 config，并在成功后登记到本进程表。
func dockerCreate(ctx context.Context, opt dockerRunOptions, configPath string) (string, error) {
	if len(opt.Name) == 0 || len(opt.Image) == 0 {
		return "", fmt.Errorf("docker 创建参数不完整")
	}
	p := opt.Ports
	portArgs := dockerPortPublishArgs(p)
	created := strconv.FormatInt(time.Now().Unix(), 10)
	args := []string{
		"create",
		"--name", opt.Name,
		"--label", DockerLabelKey + "=" + DockerLabelValue,
		"--label", DockerLabelCreated + "=" + created,
		"--add-host=host.docker.internal:host-gateway",
		"--platform", OraclePlatform(),
	}
	args = append(args, portArgs...)
	args = append(args, "-w", "/opt/media/bin", opt.Image)
	args = append(args, opt.Args...)
	cmd := exec.CommandContext(ctx, "docker", args...)
	var createStderr bytes.Buffer
	cmd.Stderr = &createStderr
	out, err := cmd.Output()
	if err != nil {
		return "", classifyDockerError("create", createStderr.String(), err)
	}
	cid := strings.TrimSpace(string(out))
	cp := exec.CommandContext(ctx, "docker", "cp", configPath, cid+":/opt/media/conf/config.ini")
	var cpStderr bytes.Buffer
	cp.Stderr = &cpStderr
	if cpErr := cp.Run(); cpErr != nil {
		rmErr := dockerRemove(cid) // 尽力清理：config 复制失败后删半成品容器
		return "", fmt.Errorf("docker cp config: %w（删容器: %v）: %s", cpErr, rmErr, cpStderr.String())
	}
	registerContainer(cid)
	return cid, nil
}

// dockerPortPublishArgs 生成 docker -p 参数列表，与 Ports 布局一致。
func dockerPortPublishArgs(p Ports) []string {
	return []string{
		"-p", fmt.Sprintf("%d:%d", p.HTTP, p.HTTP),
		"-p", fmt.Sprintf("%d:%d", p.HTTPS, p.HTTPS),
		"-p", fmt.Sprintf("%d:%d", p.RTMP, p.RTMP),
		"-p", fmt.Sprintf("%d:%d", p.RTSP, p.RTSP),
		"-p", fmt.Sprintf("%d:%d", p.RTPProxy, p.RTPProxy),
		"-p", fmt.Sprintf("%d:%d/udp", p.RTPProxy, p.RTPProxy),
		"-p", fmt.Sprintf("%d:%d", p.Shell, p.Shell),
		"-p", fmt.Sprintf("%d:%d/udp", p.RTCUDP, p.RTCUDP),
		"-p", fmt.Sprintf("%d:%d", p.RTCTCP, p.RTCTCP),
		"-p", fmt.Sprintf("%d:%d/udp", p.SRT, p.SRT),
		"-p", fmt.Sprintf("%d-%d:%d-%d", p.RTPProxyRangeStart, p.RTPProxyRangeEnd, p.RTPProxyRangeStart, p.RTPProxyRangeEnd),
		"-p", fmt.Sprintf("%d-%d:%d-%d/udp", p.RTPProxyRangeStart, p.RTPProxyRangeEnd, p.RTPProxyRangeStart, p.RTPProxyRangeEnd),
		"-p", fmt.Sprintf("%d-%d:%d-%d/udp", p.RTCPortRangeStart, p.RTCPortRangeEnd, p.RTCPortRangeStart, p.RTCPortRangeEnd),
	}
}

// dockerStart 启动已创建容器，端口冲突时返回 ErrPortUnavailable。
func dockerStart(ctx context.Context, cid string) error {
	cmd := exec.CommandContext(ctx, "docker", "start", cid)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return classifyDockerError("start", stderr.String(), err)
	}
	return nil
}

// dockerWarmFFmpegTimeout 是预热 ffmpeg 的时间上限，只防止 docker 卡死时测试无限等待。
const dockerWarmFFmpegTimeout = 30 * time.Second

// dockerWarmFFmpeg 在容器里执行一次 ffmpeg -version，让它和依赖库进入文件缓存，之后的执行不再有冷启动耗时。
func dockerWarmFFmpeg(cid string) error {
	ctx, cancel := contextWithTimeout(dockerWarmFFmpegTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "exec", cid, "ffmpeg", "-version").CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker exec ffmpeg -version: %w\n%s", err, out)
	}
	return nil
}

// dockerLogs 读取容器最近 tail 行日志并合并 stdout/stderr 文本。
func dockerLogs(cid string, tail int) string {
	if tail <= 0 {
		tail = 300
	}
	out, err := exec.Command("docker", "logs", "--tail", strconv.Itoa(tail), cid).CombinedOutput()
	if err != nil {
		return string(out) + "\n" + err.Error()
	}
	return string(out)
}

// dockerState 查询容器运行状态与退出码。
func dockerState(cid string) (running bool, exitCode int, err error) {
	out, err := exec.Command("docker", "inspect", "-f", "{{.State.Running}} {{.State.ExitCode}}", cid).Output()
	if err != nil {
		return false, 0, fmt.Errorf("docker inspect 状态: %w", err)
	}
	parts := strings.Fields(strings.TrimSpace(string(out)))
	if len(parts) < 2 {
		return false, 0, fmt.Errorf("无法解析容器状态: %q", string(out))
	}
	running = parts[0] == "true"
	exitCode, convErr := strconv.Atoi(parts[1])
	if convErr != nil {
		return false, 0, fmt.Errorf("解析退出码 %q: %w", parts[1], convErr)
	}
	return running, exitCode, nil
}

// dockerRemove 强制删除容器，不存在视为成功并反登记。
func dockerRemove(cid string) error {
	cmd := exec.Command("docker", "rm", "-f", cid)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	trim := strings.TrimSpace(stderr.String())
	if err != nil && !strings.Contains(trim, "No such container") {
		return classifyDockerError("rm", trim, err)
	}
	unregisterContainer(cid)
	return nil
}

// dockerCopyFrom 从容器拷贝文件到宿主路径；容器里没有这个文件时返回包着 ErrRemoteNotExist 的错误，
// 其余失败（容器不存在、docker 不可用等）原样返回，调用方不能把它们当成“文件不存在”。
func dockerCopyFrom(container, src, dst string) error {
	cmd := exec.Command("docker", "cp", container+":"+src, dst)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		text := strings.TrimSpace(stderr.String())
		if isDockerCopyNotFound(text) {
			return fmt.Errorf("%w: %s", ErrRemoteNotExist, text)
		}
		return fmt.Errorf("docker cp from: %w: %s", err, text)
	}
	return nil
}

// isDockerCopyNotFound 判断 docker cp 的报错是不是“容器里没有这个文件”：
// 新版本的文案是 Could not find the file ... in container ...，旧版本是 No such container:path。
func isDockerCopyNotFound(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "could not find the file") || strings.Contains(lower, "no such container:path")
}

// skipIfDockerMissing 在需要 docker 的测试中统一处理跳过或失败。
func skipIfDockerMissing(t *testing.T) {
	t.Helper()
	if DockerAvailable() {
		return
	}
	const dockerSkipMsg = "Docker 不可用，跳过 oracle 测试"
	if RequireDocker() {
		t.Fatal(dockerSkipMsg)
	}
	t.Skip(dockerSkipMsg)
}

// writeTempConfig 把合并后的 config.ini 写到 worktree tmp 目录，便于调试且满足清理要求。
func writeTempConfig(t *testing.T, moduleRoot string, content string) string {
	t.Helper()
	dir := filepath.Join(moduleRoot, "tmp", "conformance-config")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("创建临时配置目录: %v", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("config-%d.ini", time.Now().UnixNano()))
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写入临时 config: %v", err)
	}
	t.Cleanup(func() {
		if rmErr := os.Remove(path); rmErr != nil {
			t.Logf("删除临时 config: %v", rmErr)
		}
	})
	return path
}

// formatContainerName 生成唯一容器名，避免并行 go test 冲突。
func formatContainerName(pid int, seq uint64) string {
	return fmt.Sprintf("zlm-conf-%d-%d", pid, seq)
}

var containerSeq atomic.Uint64

// nextContainerSeq 生成本进程内递增的容器序号。
func nextContainerSeq() uint64 {
	return containerSeq.Add(1)
}
