package harness

import (
	"os/exec"
	"path/filepath"
	"testing"
)

const (
	// ffmpegSection 和 ffmpegBinKey 是 config.ini 里指定 ffmpeg 可执行文件的章节和键。
	ffmpegSection = "ffmpeg"
	ffmpegBinKey  = "bin"
	// ffmpegProgram 是在 PATH 里查找的程序名。
	ffmpegProgram = "ffmpeg"
)

// ffmpegOverlaysFor 按对照目标算出让被测服务用上 ffmpeg 的配置覆盖：官方版跑在自带 ffmpeg 的镜像里，
// 默认路径就能用，不需要覆盖；Go 版跑在本机，默认路径不一定存在，所以把 ffmpeg.bin 指到 lookPath 找到的绝对路径。
// 抽成纯函数，是为了不靠真实的 PATH 就能测。
func ffmpegOverlaysFor(target Target, lookPath func(string) (string, error)) ([]ConfigOverlay, error) {
	if target != TargetGo {
		return nil, nil
	}
	found, err := lookPath(ffmpegProgram)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(found)
	if err != nil {
		return nil, err
	}
	return []ConfigOverlay{{Section: ffmpegSection, Key: ffmpegBinKey, Value: abs}}, nil
}

// FFmpegOverlays 返回需要截图、拉流转码的用例启动服务时要追加的配置覆盖；Go 版目标下本机没有 ffmpeg 就跳过用例。
func FFmpegOverlays(t *testing.T) []ConfigOverlay {
	t.Helper()
	target, err := TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	overlays, err := ffmpegOverlaysFor(target, exec.LookPath)
	if err != nil {
		t.Skip("未找到 ffmpeg: " + err.Error())
	}
	return overlays
}
