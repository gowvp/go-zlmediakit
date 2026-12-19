//go:build unix

package ffmpeg

import (
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"syscall"
)

// isWindows 表示当前是不是 Windows：子进程的启动、终止和日志写法在 Unix 与 Windows 上不同。
const isWindows = false

// unknownExit 是等不到子进程退出状态（Wait 报了不是 ExitError 的错）时用的退出码，只表示失败。
const unknownExit = -1

// planCommand 把整条命令行按官方版规则切成参数，准备好 execv 风格的命令：第一个参数就是要执行的文件路径，
// 不会去 PATH 里查找（官方版直接 execv，也没有 PATH 查找）。切分失败返回失败说明，这时不会有子进程。
func planCommand(cmdLine string) (*exec.Cmd, []string, *ParseError) {
	r := ParseShellLike(cmdLine)
	if !r.OK {
		return nil, nil, &ParseError{Msg: r.ErrorMsg, Pos: r.ErrorPos}
	}
	if len(r.Args) == 0 {
		return &exec.Cmd{}, nil, nil // 没有可执行的文件，Start 会报错，走启动失败的收尾
	}
	return &exec.Cmd{Path: r.Args[0], Args: r.Args}, r.Args, nil
}

// terminate 请子进程退出：发 SIGTERM，让 FFmpeg 有机会收尾。
func terminate(cmd *exec.Cmd) {
	signalProcess(cmd, syscall.SIGTERM)
}

// forceKill 强制结束子进程：发 SIGKILL。
func forceKill(cmd *exec.Cmd) {
	signalProcess(cmd, syscall.SIGKILL)
}

// signalProcess 给子进程发信号；子进程恰好已经退出不算错误。
func signalProcess(cmd *exec.Cmd, sig os.Signal) {
	if err := cmd.Process.Signal(sig); err != nil && !errors.Is(err, os.ErrProcessDone) {
		slog.Warn("给子进程发信号失败", "pid", cmd.Process.Pid, "signal", sig.String(), "err", err)
	}
}

// exitCode 把 cmd.Wait 的结果换成官方版口径的退出码：官方版取状态字的高 8 位，所以被信号结束（包括被我们终止）算 0。
func exitCode(waitErr error, _ bool) int {
	if waitErr == nil {
		return 0
	}
	var ee *exec.ExitError
	if !errors.As(waitErr, &ee) {
		return unknownExit
	}
	if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 0
	}
	return ee.ExitCode()
}
