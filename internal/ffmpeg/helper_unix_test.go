//go:build unix

package ffmpeg

import (
	"os"
	"os/signal"
	"syscall"
)

// runIgnoreTerm 让假 FFmpeg 忽略 SIGTERM 后一直睡下去，用来验证宽限期过后会被强制结束；
// 先在标准输出写一行 ready，测试据此知道信号处理已经装好。
func runIgnoreTerm() int {
	signal.Ignore(syscall.SIGTERM)
	if _, err := os.Stdout.WriteString("ready\n"); err != nil {
		return 95
	}
	helperBlock()
	return 0
}
