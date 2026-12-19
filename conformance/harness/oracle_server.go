package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// linuxGoBin 用独立文件名区分镜像中的两种服务，避免覆盖镜像自带程序。
const linuxGoBin = "/opt/media/bin/MediaServerGo"

type oracleServer struct {
	target   Target
	ports    Ports
	secret   string
	httpBase string
	cid      string
	name     string
	workDir  string
	cfgPath  string
}

// startImageServer 在同一镜像里启动指定服务，保留系统与 FFmpeg 版本对应的退出值。
func startImageServer(t *testing.T, ports Ports, cfgPath string, threads int, target Target) (Server, error) {
	t.Helper()
	ctx, cancel := contextWithTimeout(2 * time.Minute)
	defer cancel()
	name := formatContainerName(os.Getpid(), nextContainerSeq())
	args := oracleMediaServerArgs(threads)
	if target == TargetGo {
		args[0] = linuxGoBin
	}
	cid, err := dockerCreate(ctx, dockerRunOptions{Name: name, Image: OracleImage(), Ports: ports, Args: args}, cfgPath)
	if err != nil {
		return nil, err
	}
	if target == TargetGo {
		if err := copyLinuxServer(ctx, t, cid); err != nil {
			return nil, errors.Join(err, dockerRemove(cid))
		}
	}
	if err := dockerStart(ctx, cid); err != nil {
		logs := dockerLogs(cid, 300)
		rmErr := dockerRemove(cid)
		return nil, errors.Join(fmt.Errorf("%w\n%s", err, logs), rmErr)
	}
	httpBase := fmt.Sprintf("http://127.0.0.1:%d", ports.HTTP)
	return &oracleServer{
		target: target, ports: ports, secret: ConformanceSecret, httpBase: httpBase,
		cid: cid, name: name, workDir: "/opt/media/bin", cfgPath: cfgPath,
	}, nil
}

// oracleMediaServerArgs 返回容器内 MediaServer 的启动参数，-t 取调用方给的线程数。
func oracleMediaServerArgs(threads int) []string {
	return []string{
		"./MediaServer",
		"-t", fmt.Sprintf("%d", threads),
		"-s", "default.pem",
		"-c", "/opt/media/conf/config.ini",
		"-l", "0",
	}
}

// Target 返回容器实际启动的服务类型，让测试台区分官方版和 Go 版。
func (o *oracleServer) Target() Target { return o.target }

// Ports 返回本实例占用的宿主机端口块。
func (o *oracleServer) Ports() Ports { return o.ports }

// Secret 返回注入 config 的 api.secret。
func (o *oracleServer) Secret() string { return o.secret }

// HTTPBaseURL 返回宿主可访问的 HTTP 根 URL。
func (o *oracleServer) HTTPBaseURL() string { return o.httpBase }

// WorkDir 返回容器内 MediaServer 工作目录路径。
func (o *oracleServer) WorkDir() string { return o.workDir }

// ConfigPath 返回容器内 config.ini 路径。
func (o *oracleServer) ConfigPath() string { return o.cfgPath }

// Logs 返回容器最近约 300 行标准输出/错误。
func (o *oracleServer) Logs() string {
	return dockerLogs(o.cid, 300)
}

// Alive 在容器已退出时返回带退出码的错误。
func (o *oracleServer) Alive() error {
	running, code, err := dockerState(o.cid)
	if err != nil {
		return err
	}
	if running {
		return nil
	}
	return fmt.Errorf("oracle 容器已退出，退出码 %d", code)
}

// Close 删除 oracle 容器并返回 docker rm 错误。
func (o *oracleServer) Close(ctx context.Context) error {
	return dockerRemove(o.cid)
}

// CopyFrom 从容器文件系统拷贝到宿主路径。
func (o *oracleServer) CopyFrom(ctx context.Context, remotePath, localPath string) error {
	return dockerCopyFrom(o.name, remotePath, localPath)
}

// copyLinuxServer 把当前工作区编译成指定架构的 Linux 程序，复制到尚未启动的容器中。
func copyLinuxServer(ctx context.Context, t *testing.T, cid string) error {
	t.Helper()
	arch, ok := strings.CutPrefix(OraclePlatform(), "linux/")
	if !ok || (arch != "amd64" && arch != "arm64") {
		return fmt.Errorf("不支持的测试平台 %q", OraclePlatform())
	}
	bin := filepath.Join(t.TempDir(), "MediaServerGo")
	cmd := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/MediaServer")
	cmd.Dir = ModuleRoot(t)
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("构建 Linux 服务: %w: %s", err, out)
	}
	cp := exec.CommandContext(ctx, "docker", "cp", bin, cid+":"+linuxGoBin)
	if out, err := cp.CombinedOutput(); err != nil {
		return fmt.Errorf("复制 Linux 服务: %w: %s", err, out)
	}
	return nil
}
