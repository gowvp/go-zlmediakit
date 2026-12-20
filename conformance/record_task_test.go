package conformance

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// 生成器每秒插入一个关键帧，按媒体时间等待能避开 GOP 切换瞬间。
	taskFPS = 15
	// 屏蔽一帧的交织顺序和编码器尾帧差异，不允许漏掉一整个 GOP。
	taskSkew = 0.15
)

// taskServer 独立启动服务，确保并行录制的回调和文件只来自本次推流。
func taskServer(t *testing.T) (harness.Server, *harness.HookServer) {
	t.Helper()
	harness.RequireFFmpeg(t)
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target.External() {
		t.Skip("事件录制需要修改缓存和检查本地文件")
	}
	h := harness.StartHookServer(t)
	s := harness.StartServer(t, harness.StartOptions{Hook: h, HookNames: []string{"on_record_mp4"}, ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("rtp_proxy", "gop_cache", "4"), hlsOverlay("protocol", "continue_push_ms", "0"),
	}})
	return s, h
}

// taskAPI 只访问本服务上的测试流，让加载、控制与事件录制共用同一组定位参数。
func taskAPI(t *testing.T, srv harness.Server, api string, args ...string) map[string]any {
	t.Helper()
	base := []string{"schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", recordLiveStream}
	m := shellAPI(t, srv, api, append(base, args...)...)
	if m["code"] != float64(0) {
		t.Fatalf("%s %v 返回 %v", api, args, m)
	}
	return m
}

// taskClip 确认返回的是该流独立目录下的指定文件，避免覆盖连续录像。
func taskClip(t *testing.T, srv harness.Server, name string, back, forward int) {
	t.Helper()
	m := taskAPI(t, srv, "startRecordTask", "path", name+".mp4", "back_ms", strconv.Itoa(back), "forward_ms", strconv.Itoa(forward))
	data, _ := m["data"].(map[string]any)
	path, _ := data["path"].(string)
	if !strings.HasSuffix(path, "/mp4_root/record/live/"+recordLiveStream+"/"+name+".mp4") {
		t.Fatalf("事件录像路径不符 %v", m)
	}
}

// taskProgress 按实收双轨时长推进事件，推流端启动耗时不会改变截取位置。
func taskProgress(t *testing.T, srv harness.Server, want int) {
	t.Helper()
	shellWaitFor(t, "接收双轨帧", func() bool {
		tracks, _ := taskAPI(t, srv, "getMediaInfo")["tracks"].([]any)
		for _, track := range tracks {
			ms, _ := track.(map[string]any)["duration"].(float64)
			if ms < float64(want) {
				return false
			}
		}
		return len(tracks) == 2
	})
}

// TestRecordTaskGOP 用同一条双轨直播验证跨 GOP、缓存不足、延时、裁尾和提前断流。
// 允许超长：保持事件调用与对应媒体时间、连续录像的起止顺序一一对应。
func TestRecordTaskGOP(t *testing.T) {
	srv, h := taskServer(t)
	ctx, cancel := context.WithTimeout(t.Context(), shellPollTimeout)
	defer cancel()
	p, err := harness.PushRTMP(ctx, "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/"+recordLiveStream, harness.StreamSpec{Video: "h264", Audio: "aac", FPS: taskFPS, Duration: 9 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Stop(); err != nil {
			t.Errorf("结束推流失败 %v %s", err, p.Logs())
		}
	}()
	waitTracksReady(t, srv, recordLiveStream)
	taskAPI(t, srv, "startRecord", "type", "1")
	taskProgress(t, srv, 1400)
	taskClip(t, srv, "short", 3000, 0)
	taskProgress(t, srv, 4400)
	taskClip(t, srv, "event", 3000, 2000)
	taskClip(t, srv, "before", 3000, 0)
	taskClip(t, srv, "trim", 3000, -1000)
	taskClip(t, srv, "after", 0, 1500)
	taskClip(t, srv, "delay", -1500, 1500)
	taskProgress(t, srv, 8300)
	if taskAPI(t, srv, "isRecording", "type", "1")["status"] != true {
		t.Fatal("事件录像打断了连续录像")
	}
	taskAPI(t, srv, "stopRecord", "type", "1")
	taskClip(t, srv, "early", 1000, 30000)
	if err := p.Wait(); err != nil {
		t.Fatalf("有限时长推流失败 %v %s", err, p.Logs())
	}
	checkRecordNotice(t, srv, h)
	taskDecode(t, srv, "short", 1, 2)
	taskDecode(t, srv, "before", 3, 4)
	taskDecode(t, srv, "trim", 2, 3)
	after := taskDecode(t, srv, "after", 1.5, 1.6)
	delay := taskDecode(t, srv, "delay", 1.5, 1.6)
	if taskFirstFrame(t, after) == taskFirstFrame(t, delay) {
		t.Fatal("延时录制仍从立即录制的同一画面开始")
	}
	taskDecode(t, srv, "early", 1.9, 2.1)
	taskDecode(t, srv, "event", 5, 6)
	if len(h.Records()) != 1 {
		t.Fatalf("连续录制以外出现了额外回调，共 %d 次", len(h.Records()))
	}
}

// TestRecordTaskVOD 在真实点播低速期间跨过直播超时，再恢复常速，必须保留完整媒体窗口。
func TestRecordTaskVOD(t *testing.T) {
	srv, h := taskServer(t)
	// 跨过第一个 GOP，避开起播时同一批次的零时间戳和首帧预读。
	dir := filepath.Join(t.TempDir(), "fixture")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := harness.GenerateFile(t.Context(), filepath.Join(dir, "slow.mp4"), harness.StreamSpec{Video: "h264", Audio: "aac", FPS: taskFPS, Duration: 5 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if err := harness.InstallFixture(t.Context(), srv, dir); err != nil {
		t.Fatal(err)
	}
	taskAPI(t, srv, "loadMP4File", "file_path", "fixture/slow.mp4", "enable_hls", "0")
	waitTracksReady(t, srv, recordLiveStream)
	taskProgress(t, srv, 1300)
	taskAPI(t, srv, "setRecordSpeed", "speed", "0.1")
	start := time.Now()
	taskClip(t, srv, "slow", 200, 900)
	shellWaitFor(t, "慢放超过直播兜底时间", func() bool {
		m := taskAPI(t, srv, "getMediaInfo")
		return time.Since(start) > 4200*time.Millisecond && hlsMinTrackFrames(m) > 5
	})
	taskAPI(t, srv, "setRecordSpeed", "speed", "1")
	taskDecode(t, srv, "slow", 1, 1.9)
	if len(h.Records()) != 0 {
		t.Fatal("单独的点播事件录像触发了连续录像回调")
	}
}

// taskDecode 对两个轨道的每一帧做解码，按实际输出的首末时间与有效帧数检查媒体时长。
func taskDecode(t *testing.T, srv harness.Server, name string, lo, hi float64) string {
	t.Helper()
	remote := recordLiveRoot + name + ".mp4"
	b := hlsWaitFile(t, srv, remote, func(b string) bool { return strings.Contains(b, "moov") })
	path := filepath.Join(t.TempDir(), name+".mp4")
	if err := os.WriteFile(path, []byte(b), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), recordLiveWait)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_entries", "frame=media_type,best_effort_timestamp_time,width,height,key_frame:stream=codec_name,sample_rate", "-of", "json", path).CombinedOutput()
	if err != nil {
		t.Fatalf("%s 解码失败 %v %s", name, err, out)
	}
	var probe struct {
		Frames  []taskFrame
		Streams []struct {
			Codec string `json:"codec_name"`
			Rate  string `json:"sample_rate"`
		}
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		t.Fatalf("%s 解码结果异常 %v %s", name, err, out[:min(256, len(out))])
	}
	var audio, video bool
	for _, tr := range probe.Streams {
		audio = audio || tr.Codec == "aac" && tr.Rate == "44100"
		video = video || tr.Codec == "h264"
	}
	if len(probe.Streams) != 2 || !audio || !video {
		t.Fatalf("%s 轨道错误 %v", name, probe.Streams)
	}
	taskCheckFrames(t, name, probe.Frames, lo, hi)
	return path
}

// taskFirstFrame 用解码后的第一张画面区分相同长度的录制，避免忽略延时也通过。
func taskFirstFrame(t *testing.T, path string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), recordLiveWait)
	defer cancel()
	b, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-i", path, "-map", "0:v", "-frames:v", "1", "-f", "hash", "-").CombinedOutput()
	if err != nil || !strings.HasPrefix(string(b), "SHA256=") {
		t.Fatalf("读取第一帧失败 %v %s", err, b)
	}
	return string(b)
}

type taskFrame struct {
	Kind          string  `json:"media_type"`
	Time          float64 `json:"best_effort_timestamp_time,string"`
	Key           int     `json:"key_frame"`
	Width, Height int
}

// taskCheckFrames 比较每条轨道的有效帧和时长，不靠容器头声明的总时长推测音频是否完整。
func taskCheckFrames(t *testing.T, name string, frames []taskFrame, lo, hi float64) {
	t.Helper()
	for kind, fps := range map[string]float64{"video": taskFPS, "audio": 44100.0 / 1024} {
		count := 0
		var first, last float64
		for _, f := range frames {
			if f.Kind != kind {
				continue
			}
			if count == 0 {
				first = f.Time
			}
			if kind == "video" && (f.Width != 320 || f.Height != 240 || count == 0 && f.Key != 1) {
				t.Fatalf("%s 第 %d 帧无效 %+v", name, count, f)
			}
			count++
			last = f.Time
		}
		t.Logf("%s %s 有效帧 %d，首末 %.3f 至 %.3f 秒", name, kind, count, first, last)
		if math.Abs(first) > taskSkew || last < lo-taskSkew || last > hi+taskSkew || math.Abs(float64(count)/fps-last) > taskSkew {
			t.Errorf("%s %s 帧数或时长不在 %.2f 至 %.2f 秒内", name, kind, lo, hi)
		}
	}
}
