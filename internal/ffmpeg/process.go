package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"time"
)

// 子进程管理的固定参数。
const (
	// killGrace 是先礼后兵的宽限期：到点先请子进程自己退出，再过这么久还没退出就强制结束（官方版 Process::kill(2000)）。
	killGrace = 2 * time.Second
	// drainWait 是子进程退出后最多再等多久让日志拷贝收尾；超过就关掉输出管道，强行结束拷贝。
	drainWait = 3 * time.Second
	// startFailedExit 是子进程没能启动时官方版得到的退出码：子进程在 execv 之前或 execv 失败后 exit(-1)，
	// 父进程取 (status & 0xFF00) >> 8，得到 255。
	startFailedExit = 255
)

// RunOptions 描述一次外部进程执行。
type RunOptions struct {
	CmdLine string        // 已经展开好的整条命令行
	LogBase string        // 日志路径前缀（已是绝对路径）；空串表示丢弃子进程的输出
	Timeout time.Duration // 从启动算起最多跑多久，到点终止子进程；0 表示一启动就终止
	notify  *runNotify    // 可选：持续拉流任务用它在日志收尾之前得知启动完成和进程退出
}

// runNotify 让调用方不必等日志收尾，就能知道子进程什么时候启动完成、什么时候退出。
// 官方版到点用非阻塞 waitpid 只看进程有没有退出，日志收尾耗时不该算进「进程还在运行」。
type runNotify struct {
	started             chan struct{} // 启动动作（成功或失败）完成后关闭，调用方据此开始计时
	exited              chan struct{} // 进程退出（或启动失败）后关闭，关闭后 code、err 才可读
	code                int           // 进程退出码，口径同 RunResult.ExitCode
	err                 error         // 没能走到启动阶段的系统错误（比如创建不了管道）
	startOnce, exitOnce sync.Once
}

// newRunNotify 创建通知对象，两个通道都未关闭。
func newRunNotify() *runNotify {
	return &runNotify{started: make(chan struct{}), exited: make(chan struct{})}
}

// markStarted 标记启动动作已完成，可重复调用；n 为 nil 时什么也不做。
func (n *runNotify) markStarted() {
	if n != nil {
		n.startOnce.Do(func() { close(n.started) })
	}
}

// markExited 记录退出码并标记进程已退出，可重复调用，只有第一次生效；n 为 nil 时什么也不做。
func (n *runNotify) markExited(code int, err error) {
	if n == nil {
		return
	}
	n.exitOnce.Do(func() {
		n.code, n.err = code, err
		close(n.exited)
	})
}

// onWait 返回给等待协程用的回调：Wait 一返回就登记退出码；n 为 nil 时返回 nil。
func (n *runNotify) onWait() func(error) {
	if n == nil {
		return nil
	}
	return func(err error) { n.markExited(exitCode(err, false), nil) }
}

// RunResult 是一次外部进程执行的结果。
type RunResult struct {
	// ExitCode 沿用官方版的口径：正常退出是退出码，被信号结束算 0（官方版只取状态字的高 8 位），启动失败是 255。
	ExitCode int
}

// Run 启动命令行描述的子进程并一直等到它结束，行为和官方版 Process::run 加 wait 一致：
// 子进程的标准输出和错误写进 LogBase.<子进程号> 日志；到 Timeout 还没结束就先请它退出，再过 2 秒强制结束。
// 命令行切分失败或启动失败（比如找不到可执行文件）不算 Run 出错，而是写日志并返回退出码 255，
// 只有系统资源不足（创建不了管道）这类情况才返回 error。
func Run(opt RunOptions) (RunResult, error) {
	return runProcess(opt, nil)
}

// runProcess 共用命令解析、启动和日志回收。截图按执行时限结束，持续拉流则等任务主动取消。
func runProcess(opt RunOptions, stop <-chan struct{}) (RunResult, error) {
	defer opt.notify.markStarted()
	cmd, args, perr := planCommand(opt.CmdLine)
	if perr != nil {
		logParseFailure(opt.LogBase, opt.CmdLine, perr)
		opt.notify.markExited(startFailedExit, nil)
		return RunResult{ExitCode: startFailedExit}, nil
	}
	pipeR, pipeW, err := os.Pipe()
	if err != nil {
		err = fmt.Errorf("创建子进程输出管道失败: %w", err)
		opt.notify.markExited(0, err)
		return RunResult{}, err
	}
	cmd.Stdout, cmd.Stderr = pipeW, pipeW
	startErr := cmd.Start()
	closeQuietly(pipeW) // 子进程已经拿到写端；父进程这份不关，读端就读不到 EOF
	if startErr != nil {
		closeQuietly(pipeR)
		logStartFailure(opt.LogBase, opt.CmdLine, args, startErr)
		opt.notify.markExited(startFailedExit, nil)
		return RunResult{ExitCode: startFailedExit}, nil
	}
	opt.notify.markStarted()
	return supervise(cmd, args, pipeR, opt, stop), nil
}

// supervise 看管一个已经启动的子进程：写日志头、拷贝输出、等它结束（超时就终止），收尾后给出退出码。
func supervise(cmd *exec.Cmd, args []string, pipeR *os.File, opt RunOptions, stop <-chan struct{}) RunResult {
	pid := cmd.Process.Pid
	lg := openChildLog(opt.LogBase, pid)
	lg.writeText(formatLogHeader(isWindows, pid, opt.CmdLine, args))
	drained := lg.drain(pipeR)
	var killed bool
	var waitErr error
	if stop == nil {
		killed, waitErr = waitOrKill(cmd, opt.Timeout, killGrace)
	} else {
		killed, waitErr = waitForStop(cmd, stop, killGrace, opt.notify.onWait())
	}
	finishLog(lg, pipeR, drained, drainWait)
	return RunResult{ExitCode: exitCode(waitErr, killed)}
}

// finishLog 子进程退出后收尾日志：先等输出拷贝结束（必要时强行结束），然后才关日志文件。
// 顺序不能反，否则子进程最后写的几行还在管道里时文件已经关了，日志尾部就丢了。
func finishLog(lg *childLog, pipeR *os.File, drained <-chan struct{}, wait time.Duration) {
	finishDrain(pipeR, drained, wait)
	lg.close()
}

// waitOrKill 等子进程退出；超过 timeout 还没退出就请它退出，再过 grace 还没退出就强制结束。
// 返回的 killed 表示子进程是不是被这里终止的，err 是 cmd.Wait 的结果。
func waitOrKill(cmd *exec.Cmd, timeout, grace time.Duration) (killed bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return waitForStop(cmd, ctx.Done(), grace, nil)
}

// waitForStop 由唯一协程负责 Wait，取消时先请求退出，超过宽限期再强制终止并回收。
// onWait 不为 nil 时，Wait 一返回就先调用它，让调用方不必等后面的日志收尾就知道进程退出了。
func waitForStop(cmd *exec.Cmd, stop <-chan struct{}, grace time.Duration, onWait func(error)) (killed bool, err error) {
	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		if onWait != nil {
			onWait(err)
		}
		done <- err
	}()
	select {
	case err = <-done:
		return false, err
	case <-stop:
	}
	terminate(cmd)
	graceTimer := time.NewTimer(grace)
	defer graceTimer.Stop()
	select {
	case err = <-done:
	case <-graceTimer.C:
		forceKill(cmd)
		err = <-done
	}
	return true, err
}

// finishDrain 等日志拷贝收尾并关闭输出管道的读端：子进程退出后管道里剩下的内容很快就能读完；
// 万一还有别的进程（比如子进程的子进程）握着写端、一直读不到 EOF，等 wait 之后关掉读端强行结束。
func finishDrain(pipeR *os.File, drained <-chan struct{}, wait time.Duration) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-drained:
	case <-timer.C:
		slog.Warn("子进程已退出但输出管道没有关闭，强行结束日志拷贝")
	}
	closeQuietly(pipeR)
	<-drained
}

// closeQuietly 关闭一个文件句柄；关闭失败不影响结果，只记一条调试日志。
func closeQuietly(f *os.File) {
	if err := f.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		slog.Debug("关闭文件句柄失败", "err", err)
	}
}
