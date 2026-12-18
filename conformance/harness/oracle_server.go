package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

type oracleServer struct {
	ports    Ports
	secret   string
	httpBase string
	cid      string
	name     string
	workDir  string
	cfgPath  string
}

// startOracleServer 创建并启动 oracle 容器，不负责注册测试清理（由 StartServer 统一处理）。
func startOracleServer(t *testing.T, ports Ports, cfgPath string, threads int) (Server, error) {
	t.Helper()
	ctx, cancel := contextWithTimeout(2 * time.Minute)
	defer cancel()
	name := formatContainerName(os.Getpid(), nextContainerSeq())
	args := oracleMediaServerArgs(threads)
	cid, err := dockerCreate(ctx, dockerRunOptions{Name: name, Image: OracleImage(), Ports: ports, Args: args}, cfgPath)
	if err != nil {
		return nil, err
	}
	if err := dockerStart(ctx, cid); err != nil {
		logs := dockerLogs(cid, 300)
		rmErr := dockerRemove(cid)
		return nil, errors.Join(fmt.Errorf("%w\n%s", err, logs), rmErr)
	}
	httpBase := fmt.Sprintf("http://127.0.0.1:%d", ports.HTTP)
	return &oracleServer{
		ports: ports, secret: ConformanceSecret, httpBase: httpBase,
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

// Target 返回 oracle 目标标识，供测试分支与金样上下文使用。
func (o *oracleServer) Target() Target { return TargetOracle }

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
