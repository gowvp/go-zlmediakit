package conformance

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestRTMPHighBitrateReadBuffer 用真实12Mbps H264推流验证小初始读取块能增长，
// 两个协议同时解码，不能把只建立连接当成验证成功。
// 允许超长：推流进程、两个播放协议和实际码率需在同一生命周期内验证。
func TestRTMPHighBitrateReadBuffer(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{})
	pushURL := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/read4k-highrate"
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-v", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=30", "-t", "12", "-an", "-c:v", "libx264", "-threads", "2", "-preset", "ultrafast", "-tune", "zerolatency", "-pix_fmt", "yuv420p", "-b:v", "12M", "-minrate", "12M", "-maxrate", "12M", "-bufsize", "6M", "-x264-params", "nal-hrd=cbr", "-g", "30", "-progress", "pipe:1", "-f", "flv", pushURL)
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	finished := false
	defer func() {
		if !finished {
			cancel()
			<-done
		}
	}()
	if ok, tracks := waitMediaInfoTracks(srv, "read4k-highrate"); !ok {
		t.Fatalf("高码率推流未登记RTSP源：%v", tracks)
	}
	var wg sync.WaitGroup
	for _, u := range []string{pushURL, "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/read4k-highrate"} {
		wg.Go(func() {
			args := []string{"-hide_banner", "-v", "error", "-xerror", "-analyzeduration", "1000000"}
			if strings.HasPrefix(u, "rtsp:") {
				args = append(args, "-rtsp_transport", "tcp")
			}
			args = append(args, "-i", u, "-t", "2", "-map", "0:v:0", "-an", "-progress", "pipe:1", "-f", "null", "-")
			b, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput()
			if err != nil || progressInt(string(b), "frame") < 45 {
				t.Errorf("高码率 %s 解码失败：%v %s", u, err, b)
				return
			}
			t.Logf("高码率 %s 解码 %d 帧", u, progressInt(string(b), "frame"))
		})
	}
	wg.Wait()
	if err := <-done; err != nil {
		t.Errorf("高码率推流失败：%v %s", err, out.String())
	}
	finished = true
	// 只读取退出后不再修改的日志。
	bytes, us := progressInt(out.String(), "total_size"), progressInt(out.String(), "out_time_us")
	if us <= 0 || bytes*8*1000000/us < 8_000_000 {
		t.Fatalf("实际码率不足8Mbps：bytes=%d us=%d %s", bytes, us, out.String())
	}
	t.Logf("输入平均 %.2f Mbps", float64(bytes*8)/float64(us))
}

// progressInt 从FFmpeg进度文本读取整数，便于核对实际输出媒体量。
func progressInt(s, key string) int64 {
	var result int64
	for line := range strings.SplitSeq(s, "\n") {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			if n, e := strconv.ParseInt(strings.TrimSpace(v), 10, 64); e == nil {
				result = n
			}
		}
	}
	return result
}
