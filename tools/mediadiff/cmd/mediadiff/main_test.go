package main

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// media 返回仓库样片路径（本包在 tools/mediadiff/cmd/mediadiff 下）。
func media(name string) string {
	return filepath.Join("..", "..", "..", "..", "testdata", "media", name)
}

// needFFprobe 本机没有 ffprobe 就跳过。
func needFFprobe(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("本机没有 ffprobe")
	}
}

// TestRun_exitCodes 相同退出 0，有差异退出 1，参数或运行错误退出 2。
func TestRun_exitCodes(t *testing.T) {
	needFFprobe(t)
	cases := []struct {
		name string
		args []string
		code int
		in   string // 输出里必须出现的文字
	}{
		{"相同", []string{media("h264_aac.mp4"), media("h264_aac.mp4")}, 0, "没有差异"},
		{"相同且带全部开关", []string{"-sizes", "-inband", "-allow-non-key-first", "-no-rebase", "-skip-a", "0", "-skip-b", "0", "-tol", "1", "-dur-tol", "1", "-fps-tol", "0.1", "-only", "video", media("h264_aac.mp4"), media("h264_aac.mp4")}, 0, "没有差异"},
		{"编码不同", []string{media("h264_aac.mp4"), media("h265_aac.mp4")}, 1, "轨道 0 编码: A=h264 B=hevc"},
		{"缺一个参数", []string{media("h264_aac.mp4")}, 2, "用法"},
		{"没有参数", nil, 2, "用法"},
		{"未知开关", []string{"-没有这个开关", "a", "b"}, 2, ""},
		{"文件不存在", []string{media("h264_aac.mp4"), media("没有这个文件.flv")}, 2, "没有这个文件"},
		{"only 取值不对", []string{"-only", "subtitle", media("h264_aac.mp4"), media("h264_aac.mp4")}, 2, "only"},
		{"负数帧数", []string{"-skip-a", "-1", media("h264_aac.mp4"), media("h264_aac.mp4")}, 2, "skip"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := run(tc.args, &out, &errOut)
			if code != tc.code {
				t.Fatalf("退出码 %d，期望 %d\nstdout: %s\nstderr: %s", code, tc.code, out.String(), errOut.String())
			}
			if tc.in != "" && !strings.Contains(out.String()+errOut.String(), tc.in) {
				t.Fatalf("输出缺少 %q\nstdout: %s\nstderr: %s", tc.in, out.String(), errOut.String())
			}
		})
	}
}
