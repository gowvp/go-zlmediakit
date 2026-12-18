// Package logx 是 log/slog 的薄封装：把命令行的日志选项（--level、--max_day、--log-slice、
// --log-size、--log-dir）映射成 slog 的级别和「控制台 + 滚动日志文件」处理器。
//
// 日志的格式和文字由 slog 决定，不和官方版比较；这里要和官方版一致的只有
// 「选项被接受并生效」：级别过滤、日志目录与文件名（YYYY-MM-DD_NN.log）、
// 按大小切片、按个数和天数清理。
package logx

import (
	"context"
	"io"
	"log/slog"
	"os"
	"time"
)

const (
	// LevelTrace 对应官方版的 LTrace，比 slog 自带的 Debug 还低一档。
	LevelTrace = slog.Level(-8)
	// LevelDebug、LevelInfo、LevelWarn、LevelError 对应官方版的 LDebug 到 LError。
	LevelDebug = slog.LevelDebug
	LevelInfo  = slog.LevelInfo
	LevelWarn  = slog.LevelWarn
	LevelError = slog.LevelError

	// upstreamLevelMax 是官方版日志等级选项的最大值（LError）。
	upstreamLevelMax = 4
	// levelStep 是相邻两个官方等级在 slog 里的间隔：0 到 4 依次对应 -8、-4、0、4、8。
	levelStep = 4
	// levelBase 是官方等级 0（LTrace）对应的 slog 级别。
	levelBase = -8
	// bytesPerMB 是 --log-size 的单位。
	bytesPerMB = 1 << 20
)

// Options 是日志配置，字段与命令行选项一一对应。零值里 Level 为 0（Trace），
// 调用方必须传入命令行解析后的值（官方版默认是 1，即 Debug）。
type Options struct {
	Level     int              // --level：0~4 对应 Trace、Debug、Info、Warn、Error，越界会被夹到这个范围
	Dir       string           // --log-dir：日志目录，为空表示只输出到控制台
	MaxDay    int              // --max_day：日志最多保存天数，小于 2 按 1 处理
	MaxSlice  int              // --log-slice：最多保留的日志文件个数，小于 2 按 1 处理
	MaxSizeMB int              // --log-size：单个日志文件最大容量（MB），小于 2 按 1 处理
	Console   io.Writer        // 控制台输出，为 nil 时用标准输出（官方版的控制台通道也写标准输出）
	Now       func() time.Time // 当前时间，为 nil 时用 time.Now；测试注入用来验证跨天和滚动
}

// LevelFromUpstream 把官方版的日志等级选项（0~4）映射成 slog 级别：
// 0、1、2、3、4 依次对应 -8、-4、0、4、8。越界的值先夹到 0~4，和官方版 main 里的处理一致。
func LevelFromUpstream(n int) slog.Level {
	n = min(max(n, 0), upstreamLevelMax)
	return slog.Level(levelBase + n*levelStep)
}

// levelName 返回级别在日志里显示的名字；Trace 是自定义级别，slog 默认会显示成 DEBUG-4，这里改成 TRACE。
func levelName(l slog.Level) string {
	if l == LevelTrace {
		return "TRACE"
	}
	return l.String()
}

// replaceLevel 把日志属性里的级别名换成 levelName 的结果，其余属性原样保留。
func replaceLevel(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.LevelKey {
		if l, ok := a.Value.Any().(slog.Level); ok {
			return slog.String(slog.LevelKey, levelName(l))
		}
	}
	return a
}

// nopCloser 是不需要释放资源时返回的 io.Closer。
type nopCloser struct{}

// Close 什么也不做。
func (nopCloser) Close() error { return nil }

// New 按选项创建日志器。返回的 io.Closer 用来在退出时关闭日志文件。
// 日志目录不可用（比如创建不了目录）时，仍然返回只写控制台的可用日志器，同时返回非空的错误，
// 由调用方决定是否提示；官方版遇到这种情况也是继续运行。
func New(opts Options) (*slog.Logger, io.Closer, error) {
	console := opts.Console
	if console == nil {
		console = os.Stdout
	}
	w := console
	var closer io.Closer = nopCloser{}
	var fileErr error
	if opts.Dir != "" {
		rf, err := newRollingFile(rollingConfig{
			dir:      opts.Dir,
			maxDay:   atLeastOne(opts.MaxDay),
			maxCount: atLeastOne(opts.MaxSlice),
			maxSize:  int64(atLeastOne(opts.MaxSizeMB)) * bytesPerMB,
			now:      opts.Now,
		})
		if err != nil {
			fileErr = err
		} else {
			w = io.MultiWriter(console, rf)
			closer = rf
		}
	}
	h := slog.NewTextHandler(w, &slog.HandlerOptions{Level: LevelFromUpstream(opts.Level), ReplaceAttr: replaceLevel})
	return slog.New(h), closer, fileErr
}

// atLeastOne 实现官方版「小于 2 按 1 处理」的下限规则（0 和负数同样按 1）。
func atLeastOne(n int) int {
	return max(n, 1)
}

// Trace 在 Trace 级别记一条日志；slog 没有 Trace 方法，这里补一个。
func Trace(l *slog.Logger, msg string, args ...any) {
	l.Log(context.Background(), LevelTrace, msg, args...)
}
