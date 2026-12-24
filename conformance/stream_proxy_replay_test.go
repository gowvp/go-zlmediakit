package conformance

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// 两个配置使用同一组流名和媒体参数，只改变重连策略。
	replayStream  = "relay"
	replayKey     = "__defaultVhost__/live/" + replayStream
	replayCamera  = "camerartsp"
	replayTimeout = 15 * time.Second
	// 缓冲能容纳数秒双轨输出，避免检查管理接口时堵住解码器。
	replayQueue = 512
)

// TestStreamProxyReplay 直接让同一个解码进程跨越断流，防止重新连接的观众掩盖原会话已被关闭。
// 允许超长：两档重连和重试耗尽共用同一组观众检查，放在一起核对退出时机。
func TestStreamProxyReplay(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, reset := range []string{"0", "1"} {
		t.Run("reset"+reset, func(t *testing.T) {
			srv, raw, camera := startReplay(t, reset)
			viewer := watchReplay(t, srv)
			viewer.decode(t)
			stopReplay(t, srv, camera, reset == "0")
			if reset == "1" {
				viewer.closed(t)
			}
			_, next := proxyCamera(t, srv, "rtsp")
			waitReplay(t, srv)
			if reset == "1" {
				viewer = watchReplay(t, srv)
			}
			viewer.decode(t)
			if reset == "0" {
				stopReplay(t, srv, next, true)
				replayResize(t, srv, raw)
			}
			if del := shellAPI(t, srv, "delStreamProxy", "key", replayKey); del["code"] != float64(0) {
				t.Fatal(del)
			}
			waitReplayGone(t, srv)
			viewer.closed(t)
		})
	}
	t.Run("exhaust", func(t *testing.T) {
		srv, _, camera := startReplay(t, "0")
		viewer := watchReplay(t, srv)
		viewer.decode(t)
		stopReplay(t, srv, camera, true)
		viewer.leave(t)
		shellWaitFor(t, "断流期间最后一位观众退出", func() bool {
			data, _ := shellAPI(t, srv, "getProxyInfo", "key", replayKey)["data"].(map[string]any)
			return data["totalReaderCount"] == float64(0)
		})
		checkReplayStatus(t, srv, 0)
		waitReplayGone(t, srv)
	})
}

// startReplay 关闭续推，缩短等待不存在的源的时间，让仅有的一次重试能在测试时限内结束。
func startReplay(t *testing.T, reset string) (harness.Server, string, *harness.Pusher) {
	t.Helper()
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		{Section: "protocol", Key: "continue_push_ms", Value: "0"},
		{Section: "general", Key: "resetWhenRePlay", Value: reset},
		{Section: "general", Key: "maxStreamWaitMS", Value: "1200"},
		{Section: "rtsp", Key: "directProxy", Value: "1"},
	}})
	raw, cam := proxyCamera(t, srv, "rtsp")
	add := shellAPI(t, srv, "addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", replayStream, "url", raw, "enable_hls", "0", "retry_count", "1")
	if add["code"] != float64(0) {
		t.Fatal(add, cam.Logs())
	}
	shellWaitFor(t, "输出首次登记", func() bool { return streamOnline(srv, replayStream) })
	return srv, raw, cam
}

// stopReplay 等代理确认上游断开，再检查转换输出在重试期间的可见性。
func stopReplay(t *testing.T, srv harness.Server, cam *harness.Pusher, keep bool) {
	t.Helper()
	if err := cam.Stop(); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "断源且代理进入重试", func() bool {
		data, _ := shellAPI(t, srv, "getProxyInfo", "key", replayKey)["data"].(map[string]any)
		return data["rePullCount"] != nil && data["status_str"] != "playing" && !replayRTSP(t, srv) && !streamOnline(srv, replayCamera)
	})
	if streamOnline(srv, replayStream) != keep {
		t.Fatalf("断源时 RTMP 登记应为 %t", keep)
	}
	readers := 0
	if keep {
		readers = 1
	}
	checkReplayStatus(t, srv, readers)
}

// checkReplayStatus 官方两种配置断线后数字状态都保持 0，当前连接状态看文字，人数按保留的输出实时统计。
func checkReplayStatus(t *testing.T, srv harness.Server, readers int) {
	t.Helper()
	for _, name := range []string{"getProxyInfo", "listStreamProxy"} {
		result := shellAPI(t, srv, name, "key", replayKey)
		value := result["data"]
		if name == "listStreamProxy" {
			rows, ok := value.([]any)
			if !ok || len(rows) != 1 {
				t.Fatalf("重试中缺少代理 %v", result)
			}
			value = rows[0]
		}
		data, _ := value.(map[string]any)
		status, _ := data["status_str"].(string)
		if data["status"] != float64(0) || !strings.HasPrefix(status, "play shutdown: ") || data["totalReaderCount"] != float64(readers) {
			t.Errorf("%s 重试中应为 status=0 readers=%d，实际 status=%v status_str=%q readers=%v", name, readers, data["status"], status, data["totalReaderCount"])
		}
	}
}

// replayRTSP 单独检查直代理的登记，它随上游注销，不受转换输出保留策略影响。
func replayRTSP(t *testing.T, srv harness.Server) bool {
	t.Helper()
	return shellAPI(t, srv, "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", replayStream)["code"] == float64(0)
}

// waitReplay 要求重新拉流成功，保留的旧登记不能证明上游恢复。
func waitReplay(t *testing.T, srv harness.Server) {
	t.Helper()
	shellWaitFor(t, "重新接入", func() bool {
		data, _ := shellAPI(t, srv, "getProxyInfo", "key", replayKey)["data"].(map[string]any)
		return data["status_str"] == "playing" && streamOnline(srv, replayStream) && replayRTSP(t, srv)
	})
}

// waitReplayGone 同时验证重试任务和媒体登记被回收，防止后台继续重拉。
func waitReplayGone(t *testing.T, srv harness.Server) {
	t.Helper()
	shellWaitFor(t, "代理和输出注销", func() bool {
		return !streamOnline(srv, replayStream) && !replayRTSP(t, srv) && shellAPI(t, srv, "getProxyInfo", "key", replayKey)["code"] != float64(0)
	})
}

// replayResize 同一地址改分辨率，后来观众不得从播放缓存解出旧尺寸。
func replayResize(t *testing.T, srv harness.Server, raw string) {
	t.Helper()
	cam, err := harness.PushRTSP(t.Context(), raw, harness.StreamSpec{Video: "h264", Audio: "aac", Width: 640, Height: 360}, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cam.Stop(); err != nil {
			t.Error(err)
		}
	})
	waitReplay(t, srv)
	ctx, cancel := context.WithTimeout(t.Context(), replayTimeout)
	defer cancel()
	out, err := gbProbe(ctx, "rtmp", replayURL(srv))
	if err != nil {
		t.Fatal(err)
	}
	var sample gbSample
	if err := json.Unmarshal(out, &sample); err != nil {
		t.Fatal(err)
	}
	var count int
	for _, f := range sample.Frames {
		if f.Kind != "video" {
			continue
		}
		if f.Width != 640 || f.Height != 360 {
			t.Fatalf("新观众读到旧帧 %+v", f)
		}
		count++
	}
	if count == 0 {
		t.Fatal("新编码没有可解码视频")
	}
	t.Logf("更换编码后解码 %d 帧 640x360", count)
}

// replayURL 只读取代理的输出，避免误看摄像头原流。
func replayURL(srv harness.Server) string {
	return "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/" + replayStream
}

type replayViewer struct {
	cancel context.CancelFunc
	lines  chan string
	done   chan error
	last   map[string]float64
	stderr bytes.Buffer
}

// watchReplay 实时读取 ffprobe 解码结果，限定进程寿命以防断流测试卡住。
func watchReplay(t *testing.T, srv harness.Server) *replayViewer {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*replayTimeout)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-analyzeduration", "300000", "-show_entries", "frame=media_type,key_frame,best_effort_timestamp_time,width,height,nb_samples:stream=codec_name,sample_rate", "-of", "compact", replayURL(srv))
	v := &replayViewer{cancel: cancel, lines: make(chan string, replayQueue), done: make(chan error, 1), last: map[string]float64{}}
	cmd.Stderr = &v.stderr
	r, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(v.lines)
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			select {
			case v.lines <- sc.Text():
			case <-ctx.Done():
			}
		}
		v.done <- errors.Join(sc.Err(), cmd.Wait())
	}()
	return v
}

// decode 按轨道检查时间戳和解码帧，跨重连时沿用同一个观众的末帧时间。
// 允许超长：读取、解析和计数在同一个超时范围内完成，便于直接报告出错帧。
func (v *replayViewer) decode(t *testing.T) {
	t.Helper()
	timer := time.NewTimer(replayTimeout)
	defer timer.Stop()
	video, audio := 0, 0
	first := v.last["video"]
	key := false
	for video < 20 || audio < 45 || !key {
		select {
		case line, ok := <-v.lines:
			if !ok {
				t.Fatalf("观众提前结束 %v %s", <-v.done, v.stderr.String())
			}
			if !strings.HasPrefix(line, "frame|") {
				continue
			}
			fields := map[string]string{}
			for part := range strings.SplitSeq(line, "|") {
				k, value, _ := strings.Cut(part, "=")
				fields[k] = value
			}
			typ := fields["media_type"]
			ts, err := strconv.ParseFloat(fields["best_effort_timestamp_time"], 64)
			if err != nil || ts < v.last[typ] {
				t.Fatalf("时间戳异常 %s 上一帧 %.3f，%v", line, v.last[typ], err)
			}
			v.last[typ] = ts
			if typ == "video" && fields["width"] == "320" && fields["height"] == "240" {
				video++
				key = key || fields["key_frame"] == "1"
			}
			if typ == "audio" && fields["nb_samples"] == "1024" {
				audio++
			}
		case <-timer.C:
			t.Fatalf("解码超时 视频 %d 音频 %d 末帧 %v", video, audio, v.last)
		}
	}
	if v.last["video"] <= first {
		t.Fatal("视频时间戳没有前进")
	}
	t.Logf("观众 %p 视频 %d 帧 320x240，音频 %d 帧，时间 %.3f → %v", v, video, audio, first, v.last)
}

// leave 主动终止仍在等待下一帧的解码器，确认退出原因后再检查服务端读者变化。
func (v *replayViewer) leave(t *testing.T) {
	t.Helper()
	v.cancel()
	var exited *exec.ExitError
	if err := <-v.done; !errors.As(err, &exited) {
		t.Fatalf("主动退出前观众已结束 %v", err)
	}
}

// closed 要求进程确实读到流结束，核对解码器识别出的音频格式。
func (v *replayViewer) closed(t *testing.T) {
	t.Helper()
	timer := time.NewTimer(replayTimeout)
	defer timer.Stop()
	var audio bool
	for {
		select {
		case line, ok := <-v.lines:
			if !ok {
				if err := <-v.done; err != nil || !audio {
					t.Fatalf("观众关闭 %v AAC 44100=%t %s", err, audio, v.stderr.String())
				}
				return
			}
			audio = audio || strings.Contains(line, "codec_name=aac|sample_rate=44100")
		case <-timer.C:
			t.Fatalf("观众 %p 没有随输出注销", v)
		}
	}
}
