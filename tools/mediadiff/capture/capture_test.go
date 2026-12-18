package capture

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestArgs_sources 六种来源各自生成正确的 ffmpeg 参数：输出格式、RTSP 走 TCP、按秒或按帧停止。
func TestArgs_sources(t *testing.T) {
	cases := []struct {
		name string
		src  Source
		want string
	}{
		{"HTTP-FLV", Source{URL: "http://127.0.0.1:8080/live/a.live.flv", Duration: 3 * time.Second, Output: "o.flv"},
			"-hide_banner -loglevel error -y -i http://127.0.0.1:8080/live/a.live.flv -t 3 -c copy -f flv o.flv"},
		{"HTTP-TS", Source{URL: "http://h/live/a.live.ts", Frames: 30, Output: "o.ts"},
			"-hide_banner -loglevel error -y -i http://h/live/a.live.ts -frames:v 30 -c copy -f mpegts o.ts"},
		{"HTTP-fMP4", Source{URL: "http://h/live/a.live.mp4", Duration: 1500 * time.Millisecond, Output: "o.mp4"},
			"-hide_banner -loglevel error -y -i http://h/live/a.live.mp4 -t 1.5 -c copy -f mp4 o.mp4"},
		{"RTMP", Source{URL: "rtmp://h:1935/live/a", Frames: 10, Output: "o.flv"},
			"-hide_banner -loglevel error -y -i rtmp://h:1935/live/a -frames:v 10 -c copy -f flv o.flv"},
		{"RTSP", Source{URL: "rtsp://h:554/live/a", Duration: 2 * time.Second, Output: "o.ts"},
			"-hide_banner -loglevel error -y -rtsp_transport tcp -i rtsp://h:554/live/a -t 2 -c copy -f mpegts o.ts"},
		{"HLS", Source{URL: "http://h/live/a/hls.m3u8", Frames: 60, Output: "o.ts"},
			"-hide_banner -loglevel error -y -i http://h/live/a/hls.m3u8 -frames:v 60 -c copy -f mpegts o.ts"},
		{"显式指定格式", Source{URL: "rtmp://h/live/a", Frames: 5, Format: "matroska", Output: "o.mkv"},
			"-hide_banner -loglevel error -y -i rtmp://h/live/a -frames:v 5 -c copy -f matroska o.mkv"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args, err := Args(tc.src)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(args, " "); got != tc.want {
				t.Fatalf("参数不符\n期望: %s\n实际: %s", tc.want, got)
			}
		})
	}
}

// TestArgs_errors 空地址、不支持的协议、秒数与帧数二选一、没写输出、不支持的格式都拒绝，错误里写明原因。
func TestArgs_errors(t *testing.T) {
	ok := Source{URL: "rtmp://h/live/a", Frames: 1, Output: "o.flv"}
	cases := []struct {
		name   string
		mutate func(s *Source)
		in     string
	}{
		{"空地址", func(s *Source) { s.URL = "" }, "地址"},
		{"不支持的协议", func(s *Source) { s.URL = "ftp://h/a.flv" }, "协议"},
		{"带空白的地址", func(s *Source) { s.URL = "rtmp://h/live/a b" }, "地址"},
		{"以横杠开头的地址", func(s *Source) { s.URL = "-i" }, "地址"},
		{"秒数和帧数都没给", func(s *Source) { s.Frames = 0 }, "二选一"},
		{"秒数和帧数都给了", func(s *Source) { s.Duration = time.Second }, "二选一"},
		{"负数帧数", func(s *Source) { s.Frames = -1 }, "二选一"},
		{"帧数过大", func(s *Source) { s.Frames = MaxFrames + 1 }, "上限"},
		{"秒数过大", func(s *Source) { s.Frames = 0; s.Duration = MaxDuration + time.Second }, "上限"},
		{"没写输出", func(s *Source) { s.Output = "" }, "输出"},
		{"不支持的格式", func(s *Source) { s.Format = "avi" }, "格式"},
		{"无法推断格式", func(s *Source) { s.Output = "o.bin" }, "格式"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := ok
			tc.mutate(&s)
			_, err := Args(s)
			if err == nil || !strings.Contains(err.Error(), tc.in) {
				t.Fatalf("err=%v，应含 %q", err, tc.in)
			}
		})
	}
}

// TestRun_failure 来源连不上时 ffmpeg 失败，错误里要带上 ffmpeg 的输出方便排查。
func TestRun_failure(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("本机没有 ffmpeg")
	}
	out := filepath.Join(t.TempDir(), "o.flv")
	src := Source{URL: "http://127.0.0.1:1/不存在.flv", Frames: 3, Output: out}
	err := Run(context.Background(), src)
	if err == nil || !strings.Contains(err.Error(), "ffmpeg") {
		t.Fatalf("连不上的地址应当报错并带上 ffmpeg 的输出: %v", err)
	}
}
