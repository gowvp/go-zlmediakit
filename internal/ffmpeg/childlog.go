package ffmpeg

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 子进程日志文件的权限：目录 rwxr-xr-x、文件 rw-r--r--，和官方版用默认 umask 创建出来的一致。
const (
	logDirPerm  = 0o755
	logFilePerm = 0o644
)

// logProcessMarker 是日志里「下面开始是子进程自己的输出」的分隔行。
const logProcessMarker = "\r\n#### process log #####\r\n"

// uvErrnoText 是官方版（用 libuv 取错误文字）对常见 errno 的描述；表里没有的 errno，libuv 给的是 "Unknown system error"。
var uvErrnoText = map[syscall.Errno]string{
	syscall.ENOENT:       "no such file or directory",
	syscall.EACCES:       "permission denied",
	syscall.ENOTDIR:      "not a directory",
	syscall.EISDIR:       "illegal operation on a directory",
	syscall.ELOOP:        "too many symbolic links encountered",
	syscall.ENAMETOOLONG: "name too long",
}

// logFileName 返回子进程日志的实际路径：Unix 上是 base.<子进程号>，Windows 上是 base.<毫秒时间戳>。
func logFileName(base string, windows bool, pid int, nowMillis int64) string {
	if windows {
		return base + "." + strconv.FormatInt(nowMillis, 10)
	}
	return base + "." + strconv.Itoa(pid)
}

// logPIDLine 是 Unix 日志的第一行：子进程号和整条命令行。
func logPIDLine(pid int, cmdLine string) string {
	return fmt.Sprintf("\r\n#### pid=%d,cmd=%s #####\r\n", pid, cmdLine)
}

// logArgsSection 是 Unix 日志里列出切分后参数的一段，末尾多一行 null（对应传给 execv 的空指针）。
func logArgsSection(args []string) string {
	var b strings.Builder
	b.WriteString("\r\n#### args #####\r\n")
	for i, arg := range args {
		fmt.Fprintf(&b, "arg[%d]: %s\r\n", i, arg)
	}
	fmt.Fprintf(&b, "arg[%d]: null\r\n", len(args))
	return b.String()
}

// formatLogHeader 生成子进程启动成功后写在日志开头的说明。
// Unix 版有命令行、参数列表和 process log 分隔行；Windows 版官方版只写一行子进程号和命令行，不列参数。
func formatLogHeader(windows bool, pid int, cmdLine string, args []string) string {
	if windows {
		return fmt.Sprintf("\r\n\r\n#### pid=%d,cmd=%s #####\r\n\r\n", pid, cmdLine)
	}
	return logPIDLine(pid, cmdLine) + logArgsSection(args) + logProcessMarker
}

// execFailureText 把启动失败的原因写成官方版日志里 "execv process failed:" 后面的样子：负的 errno 加括号里的文字。
func execFailureText(err error) string {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return "-1(" + err.Error() + ")"
	}
	text, ok := uvErrnoText[errno]
	if !ok {
		text = fmt.Sprintf("Unknown system error %d", -int(errno))
	}
	return fmt.Sprintf("%d(%s)", -int(errno), text)
}

// childLog 是子进程日志的写入端：指向一个日志文件，或者在不需要日志（没配日志路径、文件打不开）时丢弃全部内容。
type childLog struct {
	f *os.File
}

// openChildLog 为子进程 pid 打开日志文件（追加方式，目录不存在会创建）。base 为空表示丢弃输出；
// 文件打不开时只记一条 slog 警告并丢弃输出，不影响截图本身（官方版也是继续运行）。
func openChildLog(base string, pid int) *childLog {
	if base == "" {
		return &childLog{}
	}
	path := filepath.FromSlash(logFileName(base, isWindows, pid, time.Now().UnixMilli()))
	f, err := createLogFile(path)
	if err != nil {
		slog.Warn("打开子进程日志失败，输出将被丢弃", "path", path, "err", err)
		return &childLog{}
	}
	return &childLog{f: f}
}

// createLogFile 以追加方式打开日志文件，所在目录不存在时先创建。
func createLogFile(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), logDirPerm); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, logFilePerm)
}

// Write 实现 io.Writer：有日志文件就写进去，没有就丢弃。
func (l *childLog) Write(p []byte) (int, error) {
	if l.f == nil {
		return len(p), nil
	}
	return l.f.Write(p)
}

// writeText 写一段说明文字；写失败只记一条 slog 警告，不打断截图。
func (l *childLog) writeText(text string) {
	if _, err := io.WriteString(l, text); err != nil {
		slog.Warn("写子进程日志失败", "err", err)
	}
}

// drain 在后台把子进程的输出（r）拷进日志，读到 EOF 就结束；返回的通道在拷贝结束后关闭。
// 必须一直读，否则子进程写满管道会卡住。
func (l *childLog) drain(r io.Reader) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := io.Copy(l, r); err != nil && !errors.Is(err, os.ErrClosed) {
			slog.Warn("拷贝子进程输出失败", "err", err)
		}
	}()
	return done
}

// close 关闭日志文件；调用前拷贝协程必须已经结束。
func (l *childLog) close() {
	if l.f == nil {
		return
	}
	if err := l.f.Close(); err != nil {
		slog.Warn("关闭子进程日志失败", "err", err)
	}
}

// logParseFailure 把命令行切分失败的原因写进日志。官方版里这是子进程自己写的（pid 行加 "parse cmd line failed: …"，
// 没有换行），Go 里没有这样的子进程，由 MediaServer 代写，子进程号用 MediaServer 自己的进程号。
func logParseFailure(base, cmdLine string, perr *ParseError) {
	pid := os.Getpid()
	lg := openChildLog(base, pid)
	defer lg.close()
	lg.writeText(logPIDLine(pid, cmdLine) + perr.Error())
}

// logStartFailure 把子进程没能启动的原因写进日志（官方版是子进程在 execv 失败后自己写的，这里由 MediaServer 代写，
// 子进程号同样用 MediaServer 自己的进程号）。Windows 上官方版只在服务日志里报一条警告，不写子进程日志。
func logStartFailure(base, cmdLine string, args []string, cause error) {
	if isWindows {
		slog.Warn("启动子进程失败", "err", cause)
		return
	}
	pid := os.Getpid()
	lg := openChildLog(base, pid)
	defer lg.close()
	lg.writeText(formatLogHeader(false, pid, cmdLine, args) + "execv process failed:" + execFailureText(cause) + "\r\n")
}
