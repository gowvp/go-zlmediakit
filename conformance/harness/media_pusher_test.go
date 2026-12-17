package harness

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// pusherWaitTimeout 是等辅助进程输出某段日志的最长时间，只在测试机器极慢时才会用到。
const pusherWaitTimeout = 10 * time.Second

// pusherHelper 是测试二进制被当作“推流进程”运行时的行为，由第一个参数决定：
// spam 每毫秒输出一行 line，直到被杀；ignoreint 忽略中断信号，输出 ready 后一直不退出（模拟不听话的 ffmpeg）；
// exit3 输出 boom 后以退出码 3 结束；sleep 什么都不输出，一直不退出。
func pusherHelper(args []string) {
	switch args[0] {
	case "spam":
		for {
			mustWrite(os.Stdout, "line\n")
			time.Sleep(time.Millisecond)
		}
	case "ignoreint":
		signal.Ignore(os.Interrupt)
		mustWrite(os.Stdout, "ready\n")
		blockUntilKilled()
	case "exit3":
		mustWrite(os.Stderr, "boom\n")
		os.Exit(3)
	case "sleep":
		blockUntilKilled()
	}
}

// startHelperPusher 用测试二进制自身启动一个推流辅助进程，走的是和真实推流完全相同的启动、收集日志、等待逻辑。
// 测试结束时兜底结束进程。
func startHelperPusher(t *testing.T, ctx context.Context, mode string) *Pusher {
	t.Helper()
	t.Setenv("ZLM_HARNESS_HELPER", "pusher")
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	p, err := startPusher(ctx, os.Args[0], "-test.run=^TestHelperProcess$", "--", mode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = p.Stop() // 尽力清理：测试提前失败时兜底结束辅助进程，结果不影响用例
	})
	return p
}

// waitForLogs 轮询推流进程的日志，直到出现 want 或超时；用来确认辅助进程已经跑到了某个位置，不靠固定睡眠。
func waitForLogs(t *testing.T, p *Pusher, want string) {
	t.Helper()
	deadline := time.Now().Add(pusherWaitTimeout)
	for !strings.Contains(p.Logs(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("等待日志 %q 超时，目前日志 %q", want, p.Logs())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestPusher_stopInterruptsAndIsRepeatable Stop 能结束一个一直不退出的进程，返回 nil；
// 重复 Stop、再 Wait 都不会因为“Wait 已经被调用过”而出错。
func TestPusher_stopInterruptsAndIsRepeatable(t *testing.T) {
	p := startHelperPusher(t, t.Context(), "sleep")
	if err := p.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := p.Stop(); err != nil {
		t.Fatalf("第二次 Stop: %v", err)
	}
	err := p.Wait()
	if err == nil || strings.Contains(err.Error(), "already called") {
		t.Fatalf("被结束的进程 Wait 应返回它的退出结果，实际 %v", err)
	}
	if p.cmd.ProcessState == nil {
		t.Fatalf("Stop 返回时进程应已经结束")
	}
}

// TestPusher_stopKillsWhenInterruptIgnored 进程忽略中断信号时，Stop 等满宽限时间后强杀，并且仍然返回 nil。
func TestPusher_stopKillsWhenInterruptIgnored(t *testing.T) {
	p := startHelperPusher(t, t.Context(), "ignoreint")
	p.grace = 200 * time.Millisecond
	waitForLogs(t, p, "ready")
	start := time.Now()
	if err := p.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if elapsed := time.Since(start); runtime.GOOS != "windows" && elapsed < p.grace {
		t.Fatalf("进程忽略了中断信号，Stop 应该等满宽限时间 %v 才强杀，实际只等了 %v", p.grace, elapsed)
	}
	if err := p.Wait(); err == nil || p.cmd.ProcessState == nil {
		t.Fatalf("强杀后 Wait 应返回退出结果: %v", err)
	}
}

// TestPusher_exitedBeforeStop 进程自己先退出时，Wait 返回它的退出错误，Stop 也返回同一个错误（不是 nil），
// 这样推流失败（比如连接被拒绝）不会被 Stop 吞掉。
func TestPusher_exitedBeforeStop(t *testing.T) {
	p := startHelperPusher(t, t.Context(), "exit3")
	err := p.Wait()
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exitErr.ExitCode() != 3 {
		t.Fatalf("Wait=%v，期望退出码 3", err)
	}
	if got := p.Stop(); got != err {
		t.Fatalf("Stop=%v，期望和 Wait 相同的 %v", got, err)
	}
	if got := p.Stop(); got != err {
		t.Fatalf("第二次 Stop=%v", got)
	}
	if !strings.Contains(p.Logs(), "boom") {
		t.Fatalf("日志没有收集到标准错误: %q", p.Logs())
	}
}

// TestPusher_contextCancelEndsProcess 上下文取消会杀掉推流进程，Wait 随即返回。
func TestPusher_contextCancelEndsProcess(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	p := startHelperPusher(t, ctx, "sleep")
	cancel()
	err := p.Wait()
	if err == nil {
		t.Fatalf("被取消的进程 Wait 应返回错误")
	}
	if got := p.Stop(); got != err {
		t.Fatalf("进程已经结束后 Stop=%v，期望 %v", got, err)
	}
}

// TestPusher_concurrentUse 多个协程同时读日志、Stop、Wait：全部返回，Stop 结果一致，Wait 结果一致；
// 在 -race 下运行能发现日志缓冲和等待结果的数据竞争。
func TestPusher_concurrentUse(t *testing.T) {
	p := startHelperPusher(t, t.Context(), "spam")
	waitForLogs(t, p, "line\n")
	const workers = 4
	stopErrs := make([]error, workers)
	waitErrs := make([]error, workers)
	logLens := make([]int, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			for range 50 {
				logLens[i] = len(p.Logs())
			}
			stopErrs[i] = p.Stop()
		})
		wg.Go(func() { waitErrs[i] = p.Wait() })
	}
	wg.Wait()
	for i := range workers {
		if stopErrs[i] != nil {
			t.Fatalf("协程 %d 的 Stop=%v", i, stopErrs[i])
		}
		if waitErrs[i] == nil || waitErrs[i] != waitErrs[0] {
			t.Fatalf("协程 %d 的 Wait=%v，期望都等于 %v", i, waitErrs[i], waitErrs[0])
		}
		if logLens[i] == 0 {
			t.Fatalf("协程 %d 读到的日志是空的", i)
		}
	}
	if !strings.Contains(p.Logs(), "line") {
		t.Fatalf("日志丢了")
	}
}

// TestPusher_nilReceiver 没有推流进程（nil）时三个方法都安全地什么都不做。
func TestPusher_nilReceiver(t *testing.T) {
	var p *Pusher
	if p.Stop() != nil || p.Wait() != nil || p.Logs() != "" {
		t.Fatalf("nil Pusher 的方法应返回零值")
	}
}

// TestStartPusher_missingBinary 找不到可执行文件时返回 exec.ErrNotFound。
func TestStartPusher_missingBinary(t *testing.T) {
	_, err := startPusher(t.Context(), "zlm-no-such-binary-for-test")
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("期望 exec.ErrNotFound，实际 %v", err)
	}
}
