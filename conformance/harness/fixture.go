package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

// InstallFixture 把测试目录复制到本用例独占的工作目录，让镜像和本地进程用同一个相对路径读取样本。
func InstallFixture(ctx context.Context, srv Server, dir string) error {
	switch s := srv.(type) {
	case *oracleServer:
		cmd := exec.CommandContext(ctx, "docker", "cp", dir, s.cid+":"+s.WorkDir()+"/")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("安装样本: %w: %s", err, out)
		}
		return nil
	case *goServer:
		return copyDir(dir, filepath.Join(s.WorkDir(), filepath.Base(dir)))
	default:
		return fmt.Errorf("服务 %T 没有独立的样本目录", srv)
	}
}

// UDPViewer 提前准备容器内的收包端，避免跨平台编译占用实际推流的观察时间。
func UDPViewer(t *testing.T, srv Server) func(string, time.Duration) ([]rtspwire.UDPSample, error) {
	t.Helper()
	addr := ServerAddr(srv, srv.Ports().RTSP)
	s, ok := srv.(*oracleServer)
	if !ok {
		return func(path string, period time.Duration) ([]rtspwire.UDPSample, error) {
			return rtspwire.VideoUDP(addr, path, period)
		}
	}
	bin := filepath.Join(t.TempDir(), "udpview")
	arch := strings.TrimPrefix(OraclePlatform(), "linux/")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "./conformance/scenarios/rtspwire/udpview")
	cmd.Dir = ModuleRoot(t)
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0", "GOFLAGS=-p=2")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("构建 UDP 观察程序 %v %s", err, out)
	}
	if err := InstallFixture(t.Context(), srv, bin); err != nil {
		t.Fatal(err)
	}
	return func(path string, period time.Duration) ([]rtspwire.UDPSample, error) {
		ctx, cancel := context.WithTimeout(t.Context(), period+30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "docker", "exec", s.cid, s.WorkDir()+"/udpview", addr, path, period.String())
		out, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("容器内 UDP 观察失败 %w %s", err, out)
		}
		var samples []rtspwire.UDPSample
		err = json.Unmarshal(out, &samples)
		return samples, err
	}
}
