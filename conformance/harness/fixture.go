package harness

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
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
