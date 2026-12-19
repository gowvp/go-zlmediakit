//go:build unix

package ffmpeg

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// ownPidLog 返回 MediaServer 代写启动失败日志时的文件路径：Unix 上后缀是 MediaServer 自己的进程号。
func ownPidLog(base string) string {
	return logFileName(base, false, os.Getpid(), 0)
}

// readFile 读文件内容，读不出来就让用例失败。
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestRun_missingBinary 找不到可执行文件时不算 Run 出错：退出码 255，日志里有头、参数列表和 execv 失败原因，
// 文件名后缀是 MediaServer 自己的进程号（官方版是子进程号）。
func TestRun_missingBinary(t *testing.T) {
	t.Parallel()
	base := filepath.Join(t.TempDir(), "ffmpeg.log")
	cmdLine := "/no/such/ffmpeg -i x"
	res := mustRun(t, RunOptions{CmdLine: cmdLine, LogBase: base, Timeout: testRunLimit})
	if res.ExitCode != startFailedExit {
		t.Fatalf("退出码 %d，期望 %d", res.ExitCode, startFailedExit)
	}
	want := formatLogHeader(false, os.Getpid(), cmdLine, []string{"/no/such/ffmpeg", "-i", "x"}) +
		"execv process failed:-2(no such file or directory)\r\n"
	if got := readFile(t, ownPidLog(base)); got != want {
		t.Fatalf("日志内容不对:\n%q\n期望:\n%q", got, want)
	}
}

// TestRun_parseFailure 命令行切分失败时退出码 255，日志里只有 pid 行和 "parse cmd line failed: …, pos: …"（末尾没有换行）。
func TestRun_parseFailure(t *testing.T) {
	t.Parallel()
	base := filepath.Join(t.TempDir(), "ffmpeg.log")
	cmdLine := "ffmpeg 'abc"
	res := mustRun(t, RunOptions{CmdLine: cmdLine, LogBase: base, Timeout: testRunLimit})
	if res.ExitCode != startFailedExit {
		t.Fatalf("退出码 %d，期望 %d", res.ExitCode, startFailedExit)
	}
	want := logPIDLine(os.Getpid(), cmdLine) + "parse cmd line failed: 缺少配对的单引号（'）, pos: 11"
	if got := readFile(t, ownPidLog(base)); got != want {
		t.Fatalf("日志内容不对:\n%q\n期望:\n%q", got, want)
	}
}

// TestRun_emptyCommandLine 命令行里没有任何参数时按启动失败处理，日志里记下原因。
func TestRun_emptyCommandLine(t *testing.T) {
	t.Parallel()
	base := filepath.Join(t.TempDir(), "ffmpeg.log")
	res := mustRun(t, RunOptions{CmdLine: "  ", LogBase: base, Timeout: testRunLimit})
	if res.ExitCode != startFailedExit {
		t.Fatalf("退出码 %d，期望 %d", res.ExitCode, startFailedExit)
	}
	want := formatLogHeader(false, os.Getpid(), "  ", nil) + "execv process failed:-1(exec: no command)\r\n"
	if got := readFile(t, ownPidLog(base)); got != want {
		t.Fatalf("日志内容不对:\n%q\n期望:\n%q", got, want)
	}
}

// TestRun_noPathSearch 可执行文件不带路径时不会去 PATH 里找（官方版直接 execv），按相对当前目录处理，所以 sh 这种命令也找不到。
func TestRun_noPathSearch(t *testing.T) {
	t.Parallel()
	res := mustRun(t, RunOptions{CmdLine: "sh -c true", Timeout: testRunLimit})
	if res.ExitCode != startFailedExit {
		t.Fatalf("退出码 %d，期望 %d", res.ExitCode, startFailedExit)
	}
}

// TestWaitOrKill_forceKillAfterGrace 子进程忽略 SIGTERM 时，等到宽限期过后改用 SIGKILL 强制结束；
// 被信号结束的子进程退出码按官方版算 0。
func TestWaitOrKill_forceKillAfterGrace(t *testing.T) {
	t.Parallel()
	const timeout, grace = 50 * time.Millisecond, 100 * time.Millisecond
	cmd, _, perr := planCommand(helperCmd(t, helperIgnoreTerm))
	if perr != nil {
		t.Fatal(perr)
	}
	stdout := startAndWaitReady(t, cmd)
	defer closeQuietly(stdout)
	start := time.Now()
	killed, err := waitOrKill(cmd, timeout, grace)
	if !killed {
		t.Fatal("子进程应当是被终止的")
	}
	if elapsed := time.Since(start); elapsed < timeout+grace {
		t.Fatalf("宽限期没到就结束了: %v", elapsed)
	}
	if ws, ok := exitStatus(err); !ok || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("应当被 SIGKILL 结束: %v", err)
	}
	if code := exitCode(err, killed); code != 0 {
		t.Fatalf("被信号结束的退出码 %d，期望 0", code)
	}
}

// startAndWaitReady 启动假 FFmpeg 并等它在标准输出写出 ready（说明已经忽略了 SIGTERM），返回标准输出的读端。
func startAndWaitReady(t *testing.T, cmd *exec.Cmd) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = w
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	closeQuietly(w)
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil || line != "ready\n" {
		t.Fatalf("假 FFmpeg 没有就绪: %q %v", line, err)
	}
	return r
}

// exitStatus 取出 cmd.Wait 错误里的 Unix 等待状态。
func exitStatus(err error) (syscall.WaitStatus, bool) {
	ee, ok := err.(*exec.ExitError)
	if !ok {
		return 0, false
	}
	ws, ok := ee.Sys().(syscall.WaitStatus)
	return ws, ok
}

// TestExecFailureText 启动失败原因的文字对齐官方版（libuv 的描述）：常见 errno 有固定文字，没有收录的写 Unknown system error。
func TestExecFailureText(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		want string
	}{
		{&os.PathError{Op: "fork/exec", Path: "/x", Err: syscall.ENOENT}, "-2(no such file or directory)"},
		{&os.PathError{Op: "fork/exec", Path: "/x", Err: syscall.EACCES}, "-13(permission denied)"},
		{&os.PathError{Op: "fork/exec", Path: "/x", Err: syscall.ENOTDIR}, "-20(not a directory)"},
		{syscall.ENOEXEC, "-8(Unknown system error -8)"},
		{os.ErrInvalid, "-1(invalid argument)"},
	}
	for _, tc := range cases {
		if got := execFailureText(tc.err); got != tc.want {
			t.Errorf("%v -> %q，期望 %q", tc.err, got, tc.want)
		}
	}
}
