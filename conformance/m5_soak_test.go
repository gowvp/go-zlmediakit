//go:build zlmsoak

package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// 正式验收固定十路录像、十路 HLS。所有播放器双轨就绪才开始计时。
	m5Streams  = 10
	m5Duration = time.Minute
	// 为十个播放器的启动时间差预留十五秒，使所有播放器在共同窗口后自然退出。
	m5PlaySeconds = 75
	// 每个样片都是 15 fps，录制和播放都至少要解出一分钟画面。
	m5MinFrames = mixedFPS * int(m5Duration/time.Second)
)

// m5Usage 保留采样时刻，CPU 单核占用按实际墙钟时间计算。
type m5Usage struct {
	at                time.Time
	cpu, rss, written int64
}

// m5Measure 使用服务句柄的真实 PID，排除测试台和 FFmpeg 的资源开销。
func m5Measure(t *testing.T, pid string) m5Usage {
	t.Helper()
	line := mixedCommand(t, "python3", filepath.Join("testdata", "m5_stats.py"), pid)
	var u m5Usage
	if n, err := fmt.Sscan(line, &u.cpu, &u.rss, &u.written); err != nil || n != 3 || u.cpu <= 0 || u.rss <= 0 || u.written < 0 {
		t.Fatalf("无效的服务采样 %q %v", line, err)
	}
	u.at = time.Now()
	return u
}

// m5SoakPlayer 复用混压的逐帧计数器，限制读片时长以检查 FFmpeg 自然退出和最终返回码。
func m5SoakPlayer(t *testing.T, srv harness.Server, name string) *mixedPlayer {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), m5Duration+mixedWarmup)
	url := srv.HTTPBaseURL() + "/live/" + name + "/hls.m3u8"
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-xerror", "-nostdin", "-threads", "1", "-filter_threads", "1", "-analyzeduration", "500000", "-re", "-i", url,
		"-t", fmt.Sprint(m5PlaySeconds), "-map", "0:v:0", "-map", "0:a:0", "-fps_mode", "passthrough", "-threads", "1", "-flush_packets", "1", "-f", "framecrc", "-")
	var log bytes.Buffer
	cmd.Stderr = &log
	t.Cleanup(cancel)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &mixedPlayer{name: name, audio: true, done: make(chan error, 1)}
	go func() {
		readErr := p.read(pipe)
		if readErr != nil {
			cancel()
		}
		if err := errors.Join(readErr, cmd.Wait()); err != nil {
			p.done <- fmt.Errorf("%s %w %s", name, err, log.String())
		}
		close(p.done)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-p.done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("回收 %s 时退出 %v", name, err)
		}
	})
	return p
}

// m5SoakObserve 在六个十秒窗口逐路核对音视频进度和在录状态，按服务进程的累计计数计算资源消耗。
func m5SoakObserve(t *testing.T, srv harness.Server, players []*mixedPlayer) {
	t.Helper()
	prev := mixedReady(t, players)
	pid, path := harness.MixedProcess(srv)
	t.Log("MediaServer", pid, path)
	mixedBuild(t, path)
	start := m5Measure(t, pid)
	peak := start.rss
	var last m5Usage
	for elapsed := mixedTick; elapsed <= m5Duration; elapsed += mixedTick {
		<-time.After(time.Until(start.at.Add(elapsed)))
		now := mixedRead(t, players)
		for i, p := range players {
			if !now[i].advanced(prev[i], true) {
				t.Fatalf("%s 播放停滞 %v → %v", p.name, prev[i], now[i])
			}
			recordLiveControl(t, srv, p.name, "1", "on")
		}
		prev = now
		last = m5Measure(t, pid)
		peak = max(peak, last.rss)
		t.Logf("窗口 %v 双轨帧数 %v RSS %d B", elapsed, now, last.rss)
	}
	delta := last.at.Sub(start.at)
	if delta < m5Duration || last.cpu <= start.cpu || last.written <= start.written {
		t.Fatalf("无效的采样窗口 %v → %v", start, last)
	}
	t.Logf("并行 %.3fs 单核 CPU %.3f%% RSS 起点/采样峰值/末次 %d/%d/%d B 进程写盘增量 %d B", delta.Seconds(), 100*float64(last.cpu-start.cpu)/float64(delta), start.rss, peak, last.rss, last.written-start.written)
}

// m5Recording 的地址和大小来自回调，下载到本机后还要核对实际文件。
type m5Recording struct {
	Stream, URL string
	Size        int64 `json:"file_size"`
}

// m5SoakClips 将十个回调逐一绑定到原流。出现重复、空片或目录串流都不能继续删除。
func m5SoakClips(t *testing.T, h *harness.HookServer) map[string]m5Recording {
	t.Helper()
	calls, err := h.WaitFor(recordHookPath, m5Streams, m5Wait)
	if err != nil {
		t.Fatal(err)
	}
	paths := make(map[string]m5Recording)
	for _, call := range calls {
		var rec m5Recording
		if err := json.Unmarshal(call.Body, &rec); err != nil {
			t.Fatal(err)
		}
		rel := recordFileRE.FindString(rec.URL)
		if rel == "" || rec.URL != "record/live/"+rec.Stream+"/"+rel || paths[rec.Stream].URL != "" || rec.Size <= 0 {
			t.Fatalf("录像回调异常 %+v", rec)
		}
		paths[rec.Stream] = rec
	}
	return paths
}

// m5SoakFile 先完整解码 MP4 的两条轨道，再核对时长和帧数，避免空片、截断或只写头部也被计为成功。
func m5SoakFile(t *testing.T, srv harness.Server, rec m5Recording) {
	t.Helper()
	if rec.URL == "" {
		t.Fatal("缺少对应流的成片")
	}
	path := checkRecordDecode(t, srv, recordRootDir+"/"+rec.URL, rec.Size)
	cmd := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-count_frames", "-select_streams", "v:0", "-show_entries", "stream=nb_read_frames,duration", "-of", "csv=p=0", path)
	out, err := cmd.CombinedOutput()
	var seconds float64
	var frames int
	if n, scanErr := fmt.Sscanf(string(out), "%f,%d", &seconds, &frames); err != nil || scanErr != nil || n != 2 || seconds < m5Duration.Seconds() || frames < m5MinFrames {
		t.Fatalf("成片不完整 %s %v %v %q", rec.URL, err, scanErr, out)
	}
	t.Logf("%s 录像 %.3fs %d 帧", rec.URL, seconds, frames)
}

// m5SoakDelete 先用错误密钥试删再回放，随后只删除当前流，下一路的回放同时检查跨流隔离。
func m5SoakDelete(t *testing.T, srv harness.Server, name string, rec m5Recording) {
	t.Helper()
	args := []string{"vhost", "__defaultVhost__", "app", "live", "stream", name}
	if r := shellAPI(t, srv, "deleteRecordDirectory", append(args, "secret", "wrong")...); r["code"] != float64(-100) {
		t.Fatalf("未拒绝错误密钥 %v", r)
	}
	m5SoakFile(t, srv, rec)
	if r := shellAPI(t, srv, "deleteRecordDirectory", args...); r["code"] != float64(0) {
		t.Fatalf("删除失败 %v", r)
	}
	if err := srv.CopyFrom(t.Context(), recordRootDir+"/record/live/"+name, filepath.Join(t.TempDir(), "removed")); !errors.Is(err, harness.ErrRemoteNotExist) {
		t.Fatalf("录像目录未删除 %s %v", name, err)
	}
}

// TestM5RecordSoak 只使用本地 Go 隔离实例，逐路执行推流、录像、HLS 双轨解码、注销与磁盘回收。
// 十路共同计时，按生命周期集中操作，任何失败都由测试清理函数回收。
func TestM5RecordSoak(t *testing.T) {
	target, err := harness.TargetFromEnv()
	if err != nil || target != harness.TargetGo {
		t.Fatalf("此进程采样仅限隔离 Go 实例 %v %v", target, err)
	}
	harness.RequireFFmpeg(t)
	h := harness.StartHookServer(t)
	srv := harness.StartServer(t, harness.StartOptions{Hook: h, HookNames: []string{"on_record_mp4"}, ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("protocol", "hls_save_path", "./www"), hlsOverlay("protocol", "continue_push_ms", "0"),
	}})
	names := make([]string, m5Streams)
	push := make([]*harness.Pusher, m5Streams)
	players := make([]*mixedPlayer, m5Streams)
	for i := range push {
		names[i] = fmt.Sprintf("m5-%02d", i)
		push[i] = harness.PushM5Sample(t, srv, names[i])
	}
	for _, name := range names {
		waitTracksReady(t, srv, name)
		recordLiveControl(t, srv, name, "1", "startRecord")
	}
	for i := range players {
		players[i] = m5SoakPlayer(t, srv, names[i])
	}
	m5SoakObserve(t, srv, players)
	for _, p := range players {
		recordLiveControl(t, srv, p.name, "1", "stopRecord")
		recordLiveControl(t, srv, p.name, "1", "off")
	}
	clips := m5SoakClips(t, h)
	m5SoakStop(t, srv, players, push)
	for _, p := range players {
		m5SoakDelete(t, srv, p.name, clips[p.name])
	}
}

// m5SoakStop 等十路播放器正常解码结束后停止推送，再核对所有协议都已注销。
func m5SoakStop(t *testing.T, srv harness.Server, players []*mixedPlayer, push []*harness.Pusher) {
	t.Helper()
	for _, p := range players {
		if err := <-p.done; err != nil {
			t.Fatal(err)
		}
		if frames := p.frames(); frames.Video < int64(m5MinFrames) || frames.Audio <= 0 {
			t.Fatalf("%s HLS 不完整 %v", p.name, frames)
		}
		t.Logf("%s HLS 解码完成 %v", p.name, p.frames())
	}
	for _, p := range push {
		if err := p.Stop(); err != nil {
			t.Fatalf("停止推流 %v %s", err, p.Logs())
		}
	}
	shellWaitFor(t, "十路媒体全部注销", func() bool {
		r := shellAPI(t, srv, "getMediaList")
		return r["code"] == float64(0) && r["data"] == nil
	})
}
