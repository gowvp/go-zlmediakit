package harness

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestHelperProcess 是被测子进程入口；未设置 ZLM_HARNESS_HELPER 时立即返回。
func TestHelperProcess(t *testing.T) {
	switch os.Getenv("ZLM_HARNESS_HELPER") {
	case "sleep":
		time.Sleep(time.Minute) // 等待被 Kill；子进程内占位，不是测试里等结果
	case "exit3":
		os.Exit(3)
	case "cli":
		cliHelper(flag.Args())
	case "pusher":
		pusherHelper(flag.Args())
	}
}

// TestExeNameFor Windows 目标应加 .exe 后缀，其它平台保持原名。
func TestExeNameFor(t *testing.T) {
	if exeNameFor("windows", "MediaServer") != "MediaServer.exe" {
		t.Fatal("windows")
	}
	if exeNameFor("linux", "MediaServer") != "MediaServer" {
		t.Fatal("linux")
	}
	if exeNameFor("darwin", "MediaServer") != "MediaServer" {
		t.Fatal("darwin")
	}
}

// startHarnessHelper 以测试二进制自身启动 helper 子进程，跨平台不依赖外部 sleep 命令。
// 返回的 done 由 watchProcess 写入一次 Wait 结果，清理逻辑只读该通道，避免重复 Wait。
func startHarnessHelper(t *testing.T, role string) (*exec.Cmd, string, chan error) {
	t.Helper()
	root := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), "ZLM_HARNESS_HELPER="+role)
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动 helper: %v", err)
	}
	done := make(chan error, 1)
	t.Cleanup(func() {
		if cmd.Process != nil {
			killErr := cmd.Process.Kill() // 尽力清理：测试提前失败时结束 helper
			if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
				t.Logf("Kill helper: %v", killErr)
			}
		}
		select {
		case waitErr := <-done:
			if waitErr != nil && !errors.Is(waitErr, os.ErrProcessDone) {
				var exitErr *exec.ExitError
				if !errors.As(waitErr, &exitErr) {
					t.Logf("Wait helper: %v", waitErr)
				}
			}
		default:
			// Close 或 watchProcess 已消费 done 中的 Wait 结果，不必再次阻塞。
		}
	})
	return cmd, root, done
}

// TestGoServer_closeRunningProcess 运行中 Close 应返回 nil 并删除运行目录，重复 Close 也很快结束。
func TestGoServer_closeRunningProcess(t *testing.T) {
	cmd, root, done := startHarnessHelper(t, "sleep")
	srv := &goServer{cmd: cmd, root: root, done: done, exited: make(chan struct{})}
	go srv.watchProcess()
	if err := srv.Alive(); err != nil {
		t.Fatalf("运行中 Alive: %v", err)
	}
	ctx := context.Background()
	if err := srv.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("运行目录应被删除: %v", err)
	}
	start := time.Now()
	if err := srv.Close(ctx); err != nil {
		t.Fatalf("第二次 Close: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("第二次 Close 应立返回")
	}
}

// TestGoServer_aliveAfterSelfExit 子进程自行退出后 Alive 应报告退出码，Close 仍返回 nil。
func TestGoServer_aliveAfterSelfExit(t *testing.T) {
	cmd, root, done := startHarnessHelper(t, "exit3")
	srv := &goServer{cmd: cmd, root: root, done: done, exited: make(chan struct{})}
	go srv.watchProcess()
	deadline := time.Now().Add(5 * time.Second)
	var aliveErr error
	for time.Now().Before(deadline) {
		aliveErr = srv.Alive()
		if aliveErr != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if aliveErr == nil || !strings.Contains(aliveErr.Error(), "退出码 3") {
		t.Fatalf("Alive=%v", aliveErr)
	}
	if err := srv.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestTailFileLines 表驱动验证日志尾行截取逻辑。
func TestTailFileLines(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.log")
	if got := tailFileLines(missing, 3); got != "" {
		t.Fatalf("不存在文件应返回空串: %q", got)
	}
	empty := filepath.Join(dir, "empty.log")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := tailFileLines(empty, 3); got != "" {
		t.Fatalf("空文件应返回空串: %q", got)
	}
	short := filepath.Join(dir, "short.log")
	if err := os.WriteFile(short, []byte("a\nb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := tailFileLines(short, 5); got != "a\nb" {
		t.Fatalf("短文件应原样: %q", got)
	}
	long := filepath.Join(dir, "long.log")
	if err := os.WriteFile(long, []byte("1\n2\n3\n4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := tailFileLines(long, 2); got != "3\n4" {
		t.Fatalf("长文件应保留尾部: %q", got)
	}
	noNL := filepath.Join(dir, "nonl.log")
	if err := os.WriteFile(noNL, []byte("x\ny\nz"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := tailFileLines(noNL, 2); got != "y\nz" {
		t.Fatalf("无末尾换行也应正确: %q", got)
	}
}
