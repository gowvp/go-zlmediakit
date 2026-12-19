//go:build windows

package ffmpeg

import (
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"syscall"
)

// isWindows 表示当前是不是 Windows：子进程的启动、终止和日志写法在 Unix 与 Windows 上不同。
const isWindows = true

// unknownExit 是等不到子进程退出状态（Wait 报了不是 ExitError 的错）时用的退出码，只表示失败。
const unknownExit = -1

// planCommand 准备 Windows 上的命令：官方版把整条命令行原样交给 CreateProcess，不做 shell 风格切分，
// 所以这里也原样作为命令行传给系统（SysProcAttr.CmdLine），窗口隐藏；可执行文件取命令行的第一段。
// Windows 上不存在切分失败，也不单独列出参数，第三个返回值恒为 nil。
func planCommand(cmdLine string) (*exec.Cmd, []string, *ParseError) {
	cmd := exec.Command(windowsProgram(cmdLine))
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: cmdLine, HideWindow: true}
	return cmd, nil, nil
}

// terminate 结束子进程：Windows 上没有可靠的办法发 SIGTERM，官方版一律立即 TerminateProcess，这里也直接结束。
func terminate(cmd *exec.Cmd) {
	killProcess(cmd)
}

// forceKill 强制结束子进程，和 terminate 一样直接结束（宽限期过后子进程应当早已不在）。
func forceKill(cmd *exec.Cmd) {
	killProcess(cmd)
}

// killProcess 结束子进程；子进程恰好已经退出不算错误。
func killProcess(cmd *exec.Cmd) {
	if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		slog.Warn("结束子进程失败", "pid", cmd.Process.Pid, "err", err)
	}
}

// exitCode 把 cmd.Wait 的结果换成官方版口径的退出码：官方版用 TerminateProcess(handle, 0) 结束超时的子进程，
// 所以被我们终止的子进程退出码算 0；其余按系统给出的退出码。
func exitCode(waitErr error, killed bool) int {
	if killed || waitErr == nil {
		return 0
	}
	var ee *exec.ExitError
	if !errors.As(waitErr, &ee) {
		return unknownExit
	}
	return ee.ExitCode()
}
