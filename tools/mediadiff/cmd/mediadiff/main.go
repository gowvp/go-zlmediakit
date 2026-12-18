// 命令 mediadiff 比较两个媒体文件（比如分别从官方版和 Go 版抓下来的同一路流）的轨道参数和逐帧信息。
// 退出码：0 没有差异，1 有差异，2 参数或运行出错。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/gowvp/go-zlmediakit/tools/mediadiff"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

const (
	// exitEqual、exitDiff、exitError 是三种退出码。
	exitEqual = 0
	exitDiff  = 1
	exitError = 2
)

// main 把命令行参数交给 run，用它的返回值作为退出码。
func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run 解析参数、读两个文件、比较并打印报告，返回退出码。单独拆出来是为了能在测试里直接调用。
func run(args []string, stdout, stderr io.Writer) int {
	opt, files, err := parseArgs(args, stderr)
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stderr, err)
		}
		return exitError
	}
	ctx := context.Background()
	probeOpt := probe.Options{ShowData: opt.RequireInbandConfig}
	a, err := probe.Run(ctx, files[0], probeOpt)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	b, err := probe.Run(ctx, files[1], probeOpt)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	rep := mediadiff.Compare(a, b, opt)
	fmt.Fprintln(stdout, rep.String())
	if rep.Equal() {
		return exitEqual
	}
	return exitDiff
}

// parseArgs 解析开关和两个位置参数，并校验取值（-only、帧数不能为负、容差不能为负）。
func parseArgs(args []string, stderr io.Writer) (mediadiff.Options, [2]string, error) {
	var opt mediadiff.Options
	var files [2]string
	fs := flag.NewFlagSet("mediadiff", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "用法: mediadiff [开关] <A 文件> <B 文件>")
		fs.PrintDefaults()
	}
	fs.BoolVar(&opt.CompareSizes, "sizes", false, "逐帧比较字节数")
	fs.BoolVar(&opt.RequireInbandConfig, "inband", false, "比较关键帧里是否带齐 SPS/PPS(/VPS)")
	fs.BoolVar(&opt.AllowNonKeyFirstFrame, "allow-non-key-first", false, "不检查视频首帧是否关键帧")
	fs.BoolVar(&opt.NoRebase, "no-rebase", false, "不把时间戳平移到以 0 开始")
	fs.IntVar(&opt.SkipFramesA, "skip-a", 0, "丢掉 A 每条视频轨开头的帧数")
	fs.IntVar(&opt.SkipFramesB, "skip-b", 0, "丢掉 B 每条视频轨开头的帧数")
	fs.Int64Var(&opt.TimestampToleranceMs, "tol", 0, "PTS/DTS 容差（毫秒）")
	fs.Int64Var(&opt.DurationToleranceMs, "dur-tol", 0, "时长容差（毫秒）")
	fs.Float64Var(&opt.FrameRateTolerance, "fps-tol", 0, "帧率容差")
	fs.StringVar(&opt.Only, "only", "", "只比较该类型的轨道：video 或 audio")
	if err := fs.Parse(args); err != nil {
		return opt, files, err
	}
	if fs.NArg() != 2 {
		fs.Usage()
		return opt, files, fmt.Errorf("需要两个文件参数，实际 %d 个", fs.NArg())
	}
	copy(files[:], fs.Args())
	return opt, files, validate(opt)
}

// validate 校验开关取值。
func validate(opt mediadiff.Options) error {
	if opt.Only != "" && opt.Only != "video" && opt.Only != "audio" {
		return fmt.Errorf("-only 只能是 video 或 audio，收到 %q", opt.Only)
	}
	if opt.SkipFramesA < 0 || opt.SkipFramesB < 0 {
		return errors.New("-skip-a / -skip-b 不能为负数")
	}
	if opt.TimestampToleranceMs < 0 || opt.DurationToleranceMs < 0 || opt.FrameRateTolerance < 0 {
		return errors.New("容差不能为负数")
	}
	return nil
}
