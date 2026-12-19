package harness

import (
	"errors"
	"path/filepath"
	"testing"
)

// TestFFmpegOverlaysFor 只有 Go 版目标才需要把 ffmpeg.bin 指到本机的 ffmpeg；官方版和外部地址模式都不覆盖，
// 本机找不到 ffmpeg 时把错误交给调用方，相对路径要补成绝对路径（服务的工作目录和测试进程不同）。
func TestFFmpegOverlaysFor(t *testing.T) {
	notFound := errors.New("not found")
	abs := filepath.Join(t.TempDir(), "ffmpeg")
	look := func(string) (string, error) { return abs, nil }
	fail := func(string) (string, error) { return "", notFound }
	relative := func(string) (string, error) { return filepath.Join("bin", "ffmpeg"), nil }
	wantRel, err := filepath.Abs(filepath.Join("bin", "ffmpeg"))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		target  Target
		look    func(string) (string, error)
		want    []ConfigOverlay
		wantErr error
	}{
		{"Go 版指向本机 ffmpeg", TargetGo, look, []ConfigOverlay{{Section: "ffmpeg", Key: "bin", Value: abs}}, nil},
		{"Go 版找不到 ffmpeg", TargetGo, fail, nil, notFound},
		{"Go 版相对路径补成绝对路径", TargetGo, relative, []ConfigOverlay{{Section: "ffmpeg", Key: "bin", Value: wantRel}}, nil},
		{"官方版不覆盖", TargetOracle, fail, nil, nil},
		{"外部地址模式不覆盖", TargetAttach, fail, nil, nil},
		{"双地址模式不覆盖", TargetDual, fail, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ffmpegOverlaysFor(c.target, c.look)
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("错误 = %v，期望 %v", err, c.wantErr)
			}
			if len(got) != len(c.want) || (len(got) == 1 && got[0] != c.want[0]) {
				t.Fatalf("覆盖 = %+v，期望 %+v", got, c.want)
			}
		})
	}
}

// TestFFmpegOverlays_oracle 目标是官方版时，对外的入口函数不返回任何覆盖，也不会因为本机没有 ffmpeg 而跳过。
func TestFFmpegOverlays_oracle(t *testing.T) {
	t.Setenv("ZLM_TARGET", "oracle")
	t.Setenv("PATH", t.TempDir())
	if got := FFmpegOverlays(t); len(got) != 0 {
		t.Fatalf("覆盖 = %+v，期望为空", got)
	}
}
