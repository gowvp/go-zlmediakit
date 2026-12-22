//go:build unix

package ffmpeg

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
)

// TestAddSource_exitedButPipeHeld 覆盖：子进程已经退出，但它留下的后台进程还握着输出管道，日志收尾要等几秒。
// 官方版到点只看进程有没有退出，所以仍应返回「ffmpeg已经退出,exit code = 145」，而不是把收尾耗时当成进程还在运行（旧写法会把「到点时日志还没收尾」当成进程仍在，远端目标直接判成功）。
func TestAddSource_exitedButPipeHeld(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := config.New()
	if _, err := cfg.Update(map[string]string{"ffmpeg.log": filepath.Join(dir, "child")}, nil, filepath.Join(dir, "config.ini")); err != nil {
		t.Fatal(err)
	}
	mgr := NewSourceManager(cfg)
	mgr.SetBin("/bin/sh")
	mgr.SetTemplate(`%s -c "sleep 3 & exit 145" %s %s`)
	key, err := mgr.AddSource("rtsp://127.0.0.1/in", "rtmp://remote.server/out", 1000, false, false, "")
	if err == nil {
		mgr.DelSource(key)
		t.Fatal("子进程已退出，到点应返回退出错误，实际成功")
	}
	if !strings.Contains(err.Error(), "ffmpeg已经退出,exit code = 145") {
		t.Fatalf("错误内容 = %q", err)
	}
}
