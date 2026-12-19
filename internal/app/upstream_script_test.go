package app

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

const (
	// upstreamScriptDir 是上游集成脚本所在目录，相对本包目录。
	upstreamScriptDir = "../../tests/integration"

	// upstreamScriptTimeout 是运行一个离线集成脚本的上限：脚本几秒就结束，留足余量是为了机器很忙时不误报。
	upstreamScriptTimeout = 2 * time.Minute
)

// TestUpstreamStartupScript 运行上游自带的集成脚本 tests/integration/test_av1_rtmp_startup.py（TEST-012）：
// 它用假的子进程验证启动辅助代码的端口预留、绑定失败后换配置重试、就绪探测失败先停掉进程再重试，
// 不需要 MediaServer 进程和 FFmpeg，所以放进 go test 一起跑。机器上没有 python3（比如部分 Windows 机器）时跳过。
func TestUpstreamStartupScript(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("机器上没有 python3，跳过上游集成脚本")
	}
	ctx, cancel := context.WithTimeout(t.Context(), upstreamScriptTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "test_av1_rtmp_startup.py")
	cmd.Dir = upstreamScriptDir
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1") // 不在仓库里留 __pycache__
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("上游集成脚本失败: %v\n%s", err, out)
	}
}
