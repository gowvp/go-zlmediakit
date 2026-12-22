package ffmpeg

import (
	"os"
	"testing"
	"time"
)

// TestRunProcess_notify 覆盖：启动完成和进程退出两个通知都会关闭，退出码和 Run 的口径一致；
// 命令启动失败时也要关闭两个通知并给出 255，调用方才不会永远等下去。
func TestRunProcess_notify(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cmd  string
		want int
	}{
		{"正常退出", os.Args[0] + " " + helperFlag + " " + helperExit + " 7", 7},
		{"启动失败", "nonexistent_ffmpeg_bin_12345 -i x", startFailedExit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			n := newRunNotify()
			if _, err := runProcess(RunOptions{CmdLine: c.cmd, notify: n}, make(chan struct{})); err != nil {
				t.Fatal(err)
			}
			for _, ch := range []<-chan struct{}{n.started, n.exited} {
				select {
				case <-ch:
				case <-time.After(waitNotify):
					t.Fatal("通知应已关闭")
				}
			}
			if n.code != c.want || n.err != nil {
				t.Fatalf("code=%d err=%v，期望 %d", n.code, n.err, c.want)
			}
		})
	}
}

// waitNotify 是等通知的上限：runProcess 返回时通知早已关闭，这里只防止失败时卡死。
const waitNotify = 5 * time.Second
