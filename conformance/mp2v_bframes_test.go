package conformance

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// 固定两个 GOP 以上的片段，覆盖首次重排、跨 GOP 和文件结尾不足一组 B 帧的情况。
const (
	mp2vFrames = 30
	mp2vFPS    = 15
	// 90kHz 和 MP4 毫秒时钟之间有一次取整误差。
	mp2vClockError = 1
)

// 允许超长：同一条真实流依次经历推流、落盘、取回与双端解码，按时间顺序写在一起便于复验。
// TestMP2VBFrames 让真实 RTSP 输入经过录像服务后按默认编辑列表解码，防止只比对压缩包而看不到裁帧。
func TestMP2VBFrames(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("protocol", "enable_mp4", "1"), hlsOverlay("protocol", "add_mute_audio", "0"),
	}})
	root := t.TempDir()
	src := filepath.Join(root, "bsource.ts")
	args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=15", "-frames:v", "30", "-c:v", "mpeg2video", "-bf", "2", "-g", "12", "-threads", "1", "-f", "mpegts", src}
	if out, err := exec.CommandContext(t.Context(), "ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("生成 MPEG-2 样片 %v %s", err, out)
	}
	url := "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/ex"
	if err := pushExtraFFmpeg(t.Context(), src, []string{"-re"}, nil, url); err != nil {
		t.Fatal(err)
	}
	summary := waitRecordedExtraFile(t.Context(), t, srv)
	dst := filepath.Join(root, "bframes")
	if err := srv.CopyFrom(t.Context(), mp4WriteExtRecordRoot, dst); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dst, "*", "*.mp4"))
	if err != nil || len(files) != 1 {
		t.Fatalf("录像文件异常 %v %v", files, err)
	}
	want, got := recordPictures(t, src, false), recordPictures(t, files[0], false)
	pts := mp2vDisplayTimes(t, files[0])
	t.Logf("源片 %d 帧，录像 %d 包，默认播放 %d 帧，时长 %dms，显示时间 %v", len(want), len(summary.Packets), len(got), summary.DurationMs, pts)
	if len(want) != mp2vFrames || len(summary.Packets) != mp2vFrames || len(got) != len(pts) {
		t.Fatal("输入帧数、成片包数或解码器帧数异常")
	}
	if srv.Target() == harness.TargetOracle {
		// 固定官方镜像在编辑列表外丢弃末两帧。仅记录其真实结果，Go 版必须保留全部画面。
		if len(got) != 28 || !slices.Equal(got, want[:28]) || pts[1] < 201-mp2vClockError || pts[1] > 201+mp2vClockError || summary.DurationMs < 2066-mp2vClockError || summary.DurationMs > 2066+mp2vClockError {
			t.Fatalf("官方重排边界变化 %v", pts)
		}
		return
	}
	if !slices.Equal(got, want) {
		t.Errorf("默认解码丢帧或画面顺序不符")
	}
	checkMP2VTimes(t, pts, summary.DurationMs)
}

// mp2vDisplayTimes 从实际解码帧读取显示时钟，不把解码顺序的包时间当作观看顺序。
func mp2vDisplayTimes(t *testing.T, file string) []int64 {
	t.Helper()
	raw, err := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-select_streams", "v:0", "-show_frames", "-show_entries", "frame=best_effort_timestamp", "-of", "json", file).Output()
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		Frames []struct {
			PTS *int64 `json:"best_effort_timestamp"`
		}
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		t.Fatal(err)
	}
	times := make([]int64, len(info.Frames))
	for i, f := range info.Frames {
		if f.PTS == nil {
			t.Fatalf("第 %d 帧缺少显示时间", i)
		}
		times[i] = *f.PTS
	}
	return times
}

// checkMP2VTimes 按固定 15fps 源对照每次画面推进，不能靠延长末尾或忽略编辑列表通过。
func checkMP2VTimes(t *testing.T, pts []int64, duration int64) {
	t.Helper()
	for i, ms := range pts {
		expected := int64(i) * time.Second.Milliseconds() / mp2vFPS
		if d := ms - expected; d < -mp2vClockError || d > mp2vClockError {
			t.Errorf("第 %d 帧显示于 %dms，预期 %dms", i+1, ms, expected)
			break
		}
	}
	if d := duration - mp2vFrames*time.Second.Milliseconds()/mp2vFPS; d < -mp2vClockError || d > mp2vClockError {
		t.Errorf("录像时长 %dms，预期两秒", duration)
	}
}
