//go:build !windows

package app

import (
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

const (
	// daemonEnv 标记当前进程是守护进程拉起的工作子进程；取值 daemonFirst 表示这是第一次启动，
	// 这时启动失败要通知守护进程一起退出（让用户看到启动失败），之后的重启失败不杀守护进程。
	daemonEnv   = "ZLM_DAEMON_CHILD"
	daemonFirst = "first"
	daemonRetry = "retry"

	// daemonRestartDelay 是工作子进程退出后，守护进程等多久再重新拉起。
	daemonRestartDelay = 3 * time.Second
)

// daemonize 实现 -d：当前进程是守护进程时，反复拉起带标记的自身副本作为工作子进程并监视，
// 子进程退出 3 秒后重启，收到 SIGINT/SIGTERM 时通知子进程退出，自己以 0 退出；这种情况 child 为 false，
// 调用方直接用返回的 code 退出。当前进程本身就是工作子进程时 child 为 true，first 表示是否第一次启动。
// 和官方版一样不脱离终端，守护进程只负责监视和重启。
func daemonize(args []string) (child, first bool, code int) {
	if mark := os.Getenv(daemonEnv); mark != "" {
		return true, mark == daemonFirst, 0
	}
	exe, err := os.Executable()
	if err != nil {
		slog.Error("取可执行文件路径失败", "err", err)
		return false, false, exitFailure
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	mark := daemonFirst
	for {
		if code, done := superviseOnce(exe, args, mark, sigs); done {
			return false, false, code
		}
		time.Sleep(daemonRestartDelay)
		mark = daemonRetry
	}
}

// superviseOnce 拉起一次工作子进程并等它结束。收到退出信号时通知子进程退出并返回 done=true；
// 子进程自己结束（或拉起失败）返回 done=false，由调用方稍后重启。
func superviseOnce(exe string, args []string, mark string, sigs <-chan os.Signal) (code int, done bool) {
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), daemonEnv+"="+mark)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		slog.Warn("启动子进程失败", "err", err)
		return 0, false
	}
	slog.Debug("启动子进程", "pid", cmd.Process.Pid)
	exited := make(chan struct{})
	go func() {
		if err := cmd.Wait(); err != nil {
			slog.Warn("子进程退出", "err", err)
		}
		close(exited)
	}()
	select {
	case <-sigs:
		slog.Warn("收到主动退出信号,关闭父进程与子进程")
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			slog.Warn("通知子进程退出失败", "err", err)
		}
		return 0, true
	case <-exited:
		return 0, false
	}
}

// killParent 在工作子进程第一次启动就失败时通知守护进程退出，避免守护进程无限重试一个起不来的服务。
func killParent() {
	if err := syscall.Kill(os.Getppid(), syscall.SIGINT); err != nil {
		slog.Warn("通知守护进程退出失败", "err", err)
	}
}
