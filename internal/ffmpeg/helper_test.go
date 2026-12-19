package ffmpeg

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"testing"
	"time"
)

// helperFlag 是测试程序被当成「假 FFmpeg」启动时的第一个参数。测试用自己的可执行文件充当子进程，
// 这样不依赖系统里装了什么命令，三个平台上写法一致。
const helperFlag = "--ffmpeg-test-helper"

// 假 FFmpeg 支持的动作，作为 helperFlag 后面的第一个参数。
const (
	helperEcho  = "echo"  // echo <文字>：往标准输出和标准错误各写一行，然后正常退出
	helperExit  = "exit"  // exit <码>：按给定退出码退出
	helperSpam  = "spam"  // spam <字节数>：往标准输出写这么多字节再退出
	helperSleep = "sleep" // sleep：一直睡下去，直到被终止
	// helperIgnoreTerm 先忽略 SIGTERM 再一直睡下去，只有被强制结束才会退出（仅 Unix）
	helperIgnoreTerm = "ignoreterm"
)

// helperSleepForever 是假 FFmpeg「一直睡」时每次睡的时长，只是为了不空转，真正的退出靠被终止。
const helperSleepForever = time.Hour

// TestMain 在测试程序被当成假 FFmpeg 启动时直接执行对应动作，否则照常跑测试。
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == helperFlag {
		os.Exit(runHelper(os.Args[2], os.Args[3:]))
	}
	os.Exit(m.Run())
}

// runHelper 执行一个假 FFmpeg 动作并返回退出码；不认识的动作返回 99。
func runHelper(action string, args []string) int {
	switch action {
	case helperEcho:
		text := ""
		if len(args) > 0 {
			text = args[0]
		}
		fmt.Fprintln(os.Stdout, "out:"+text)
		fmt.Fprintln(os.Stderr, "err:"+text)
		return 0
	case helperExit:
		code, err := strconv.Atoi(args[0])
		if err != nil {
			return 98
		}
		return code
	case helperSpam:
		n, err := strconv.Atoi(args[0])
		if err != nil {
			return 98
		}
		if _, err := io.CopyN(os.Stdout, zeroReader{}, int64(n)); err != nil {
			return 97
		}
		return 0
	case helperSleep:
		helperBlock()
	case helperIgnoreTerm:
		return runIgnoreTerm()
	}
	return 99
}

// zeroReader 不停地产出字符 x，用来生成指定大小的输出。
type zeroReader struct{}

// Read 把 p 填满字符 x。
func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

// helperBlock 让假 FFmpeg 一直睡下去；被信号终止时进程直接结束，不会返回。
func helperBlock() {
	for {
		time.Sleep(helperSleepForever)
	}
}
