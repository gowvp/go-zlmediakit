package ffmpeg

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 测试里用的时间参数。
const (
	// testRunLimit 是给「应当立刻结束」的 Run 留的上限，只在出了问题时才会用到，正常几十毫秒就返回。
	testRunLimit = 30 * time.Second
	// testShortTimeout 是触发超时终止用例里的超时时间。
	testShortTimeout = 200 * time.Millisecond
	// testSpamBytes 是「大量输出」用例里子进程写出的字节数，远大于管道缓冲区（通常 64KB）。
	testSpamBytes = 1 << 20
	// testLogTailRuns 是「日志末行不丢」用例反复执行子进程的次数：日志丢尾是偶发的竞态，次数少了抓不到。
	testLogTailRuns = 200
)

// helperCmd 拼出让测试程序充当假 FFmpeg 的整条命令行；可执行文件路径加引号，因为临时目录路径里可能有空格。
func helperCmd(t *testing.T, action string, args ...string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	quote := "'"
	if isWindows {
		quote = `"`
	}
	parts := append([]string{quote + exe + quote, helperFlag, action}, args...)
	return strings.Join(parts, " ")
}

// mustRun 执行 Run，出错就让用例失败。
func mustRun(t *testing.T, opt RunOptions) RunResult {
	t.Helper()
	res, err := Run(opt)
	if err != nil {
		t.Fatalf("Run 出错: %v", err)
	}
	return res
}

// onlyLog 找出日志前缀对应的唯一一个日志文件，返回它的路径和内容；找不到或不止一个就让用例失败。
func onlyLog(t *testing.T, base string) (path, content string) {
	t.Helper()
	matches, err := filepath.Glob(base + ".*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("期望恰好一个日志文件 %s.*，实际 %v（err=%v）", base, matches, err)
	}
	data, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	return matches[0], string(data)
}

// TestRun_exitCodeAndLog 子进程的退出码原样返回；标准输出和标准错误都进日志，日志开头有子进程号、命令行和参数列表。
func TestRun_exitCodeAndLog(t *testing.T) {
	t.Parallel()
	base := filepath.Join(t.TempDir(), "sub", "ffmpeg.log")
	cmdLine := helperCmd(t, helperEcho, "hello")
	res := mustRun(t, RunOptions{CmdLine: cmdLine, LogBase: base, Timeout: testRunLimit})
	if res.ExitCode != 0 {
		t.Fatalf("退出码 %d，期望 0", res.ExitCode)
	}
	_, content := onlyLog(t, base)
	for _, want := range []string{"#### pid=", ",cmd=" + cmdLine + " #####", "out:hello", "err:hello"} {
		if !strings.Contains(content, want) {
			t.Errorf("日志里缺少 %q:\n%s", want, content)
		}
	}
	if !isWindows && !strings.Contains(content, "\r\n#### args #####\r\narg[0]: ") {
		t.Errorf("Unix 日志里应列出参数:\n%s", content)
	}
}

// TestRun_nonZeroExit 子进程以非零退出码结束时，原样返回这个退出码。
func TestRun_nonZeroExit(t *testing.T) {
	t.Parallel()
	res := mustRun(t, RunOptions{CmdLine: helperCmd(t, helperExit, "3"), Timeout: testRunLimit})
	if res.ExitCode != 3 {
		t.Fatalf("退出码 %d，期望 3", res.ExitCode)
	}
}

// TestRun_noLogBase 没有配置日志路径时，子进程的输出被丢弃，不创建任何文件（要切换工作目录，所以不并行）。
func TestRun_noLogBase(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	res := mustRun(t, RunOptions{CmdLine: helperCmd(t, helperEcho, "x"), Timeout: testRunLimit})
	if res.ExitCode != 0 {
		t.Fatalf("退出码 %d，期望 0", res.ExitCode)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("不应创建文件: %v err=%v", entries, err)
	}
}

// TestRun_logOpenFailure 日志文件打不开（所在目录的位置被普通文件占了）时，输出被丢弃，子进程照常运行。
func TestRun_logOpenFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := mustRun(t, RunOptions{CmdLine: helperCmd(t, helperEcho, "x"), LogBase: filepath.Join(blocker, "ffmpeg.log"), Timeout: testRunLimit})
	if res.ExitCode != 0 {
		t.Fatalf("退出码 %d，期望 0", res.ExitCode)
	}
}

// TestRun_largeOutputKeptWhole 子进程输出远多于管道缓冲区时，既不会卡住，日志尾部也完整（说明拷贝收尾后才关文件）。
func TestRun_largeOutputKeptWhole(t *testing.T) {
	t.Parallel()
	base := filepath.Join(t.TempDir(), "ffmpeg.log")
	res := mustRun(t, RunOptions{CmdLine: helperCmd(t, helperSpam, strconv.Itoa(testSpamBytes)), LogBase: base, Timeout: testRunLimit})
	if res.ExitCode != 0 {
		t.Fatalf("退出码 %d，期望 0", res.ExitCode)
	}
	_, content := onlyLog(t, base)
	if !strings.HasSuffix(content, strings.Repeat("x", testSpamBytes)) {
		t.Fatalf("日志尾部不完整，总长 %d", len(content))
	}
}

// TestDrain_logTailEveryTime 子进程刚写完最后一行就退出，这一行每次都要在日志里：连续 testLogTailRuns 次，
// 管道写端写完立刻关闭，再走 Run 收尾用的 finishLog（等拷贝收尾、然后才关日志文件），日志末行每次都在
// （顺序错了、拷贝没收完就关文件，会偶发丢尾）。这里不真的启动子进程，所以又快又能反复跑。
func TestDrain_logTailEveryTime(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const tail = "last line\n"
	for i := range testLogTailRuns {
		base := filepath.Join(dir, strconv.Itoa(i), "ffmpeg.log")
		pipeR, pipeW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		lg := openChildLog(base, i)
		drained := lg.drain(pipeR)
		if _, err := pipeW.WriteString(strings.Repeat("x", i) + tail); err != nil {
			t.Fatal(err)
		}
		closeQuietly(pipeW)
		finishLog(lg, pipeR, drained, testRunLimit)
		if _, content := onlyLog(t, base); !strings.HasSuffix(content, tail) {
			t.Fatalf("第 %d 次的日志丢了末行:\n%s", i, content)
		}
	}
}

// TestRun_timeoutTerminates 子进程一直不退出时，到超时就被终止；被终止的子进程退出码按官方版算 0，并且很快就返回。
func TestRun_timeoutTerminates(t *testing.T) {
	t.Parallel()
	for _, timeout := range []time.Duration{testShortTimeout, 0} {
		start := time.Now()
		res := mustRun(t, RunOptions{CmdLine: helperCmd(t, helperSleep), Timeout: timeout})
		if res.ExitCode != 0 {
			t.Errorf("timeout=%v 退出码 %d，期望 0", timeout, res.ExitCode)
		}
		if elapsed := time.Since(start); elapsed < timeout || elapsed > testRunLimit {
			t.Errorf("timeout=%v 用时 %v 不合理", timeout, elapsed)
		}
	}
}

// TestFinishDrain_forcesClose 输出管道的写端被别人一直握着、读不到 EOF 时，等够时间后强行结束拷贝，不会一直卡住。
func TestFinishDrain_forcesClose(t *testing.T) {
	if isWindows {
		t.Skip("Windows 的匿名管道不能靠关闭读端打断阻塞的读")
	}
	t.Parallel()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(w)
	drained := (&childLog{}).drain(r)
	finishDrain(r, drained, 50*time.Millisecond)
	select {
	case <-drained:
	default:
		t.Fatal("finishDrain 返回时拷贝应当已经结束")
	}
}
