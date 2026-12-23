package ffmpeg

import (
	"os"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
)

// TestSourceLaunch_SynchronousStart 验证 launch 同步等待子进程启动完成：
// 官方版先同步完成启动命令再开始计时，launch 返回时 notify.started 必须已经关闭，
// 确保机器负载高或进程拉起慢时不把启动耗时算进后续等待时限。
func TestSourceLaunch_SynchronousStart(t *testing.T) {
	t.Parallel()
	mgr := NewSourceManager(config.New())
	mgr.SetBin(os.Args[0])
	s := &FFmpegSource{
		FullCmd: os.Args[0] + " " + helperFlag + " " + helperSleep,
	}
	child := s.launch(mgr)
	defer child.finish()

	select {
	case <-child.notify.started:
		// 正常：启动通知通道必须已关闭
	default:
		t.Fatal("launch 返回时子进程尚未完成启动通知")
	}
}
