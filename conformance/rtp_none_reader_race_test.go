package conformance

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const gbLateHookDelay = 6 * time.Second

// TestRTP_GBNoneReaderLateClose 在真实国标 PS/RTP 推流期间阻塞无人观看回调，新 RTSP/RTMP 观众进入后确认不误断。
// 允许超长：同一收流会话覆盖无人停流通知、等待期间接入真实播放器和延迟回执后的实际视频解码。
func TestRTP_GBNoneReaderLateClose(t *testing.T) {
	harness.RequireFFmpeg(t)
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target.External() {
		t.Skip("需要独立的 RTP 和 Hook 端口")
	}
	delay, repetitions := "3000", 18
	if os.Getenv("ZLM_GB_NONE_READER_FULL_DELAY") == "1" {
		delay, repetitions = "30000", 30
	}
	pkts := gbPSPacketsRepeat(t, "h264", repetitions)
	h := harness.StartHookServer(t)
	h.SetHandler(muxerNoneReaderHook, harness.HookHandler{Delay: gbLateHookDelay, Body: []byte(`{"code":0,"close":true}`)})
	srv := harness.StartServer(t, harness.StartOptions{Hook: h, HookNames: []string{"on_stream_none_reader"}, ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("general", "streamNoneReaderDelayMS", delay), hlsOverlay("general", "listen_ip", "0.0.0.0"),
		hlsOverlay("hook", "timeoutSec", "15"), hlsOverlay("hook", "retry", "0"),
		hlsOverlay("protocol", "auto_close", "0"), hlsOverlay("protocol", "enable_hls", "0"),
		hlsOverlay("protocol", "enable_ts", "0"), hlsOverlay("protocol", "enable_fmp4", "0"), hlsOverlay("protocol", "enable_hls_fmp4", "0"),
	}})
	r := shellAPI(t, srv, "openRtpServer", "stream_id", gbPlayStream, "port", "0", "tcp_mode", "1")
	if r["code"] != float64(0) || r["port"] == nil {
		t.Fatalf("开国标 RTP 端口失败 %v", r)
	}
	stop := gbPush(t, "tcp", int(r["port"].(float64)), pkts)
	defer stop()
	gbWaitSchemas(t, srv, "rtmp", "rtsp")
	// 真实初始观众完成播放并离开，触发最后读者离开的无人计时器。
	gbDecodeRTSP(t, srv)
	initialClosed := time.Now()
	if _, err := h.WaitFor(muxerNoneReaderHook, 1, muxerHookWait); err != nil {
		t.Fatal("未收到无人观看回调", err)
	}
	waiting := time.Now()
	t.Logf("首观众退出后 %s 收到无人观看回调，服务端应答阻塞 %s（配置 %sms）", waiting.Sub(initialClosed), gbLateHookDelay, delay)
	players := gbLatePlayers(t, srv)
	gbWaitLateReader(t, srv, waiting)
	// 观察真实影音接收直到回调返回后仍能保持播放，不能仅测试空壳 Source 是否存在。
	gbVerifyLateReaders(t, srv, players)
	if t.Failed() {
		return
	}
	t.Log("迟到 close=true 回调未误断在播国标流")
	if delay == "3000" {
		gbWaitSecondNoneReaderClose(t, srv, h)
	}
}

// gbLateResult 保存 FFmpeg 实际解码结果及最后报告的视频帧数。
type gbLateResult struct {
	proto  string
	err    error
	output string
}

// gbLatePlayers 启动两个独立真实解码客户端，请求8秒视频，必须跨越6秒 Hook 等待窗口。
func gbLatePlayers(t *testing.T, srv harness.Server) <-chan gbLateResult {
	t.Helper()
	result := make(chan gbLateResult, 2)
	urls := gbPlaybackURLs(srv)
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	t.Cleanup(cancel)
	for _, proto := range []string{"rtsp", "rtmp"} {
		go func() {
			args := []string{"-nostdin", "-v", "error", "-threads", "1"}
			if proto == "rtsp" {
				args = append(args, "-rtsp_transport", "tcp")
			}
			args = append(args, "-i", urls[proto], "-map", "0:v:0", "-an", "-t", "8", "-progress", "pipe:1", "-nostats", "-f", "null", "-")
			out, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput()
			result <- gbLateResult{proto, err, string(out)}
		}()
	}
	return result
}

// gbWaitLateReader 从真实 getMediaList 验证两种协议都已订阅，且时间仍在等待中的 Hook 之内。
func gbWaitLateReader(t *testing.T, srv harness.Server, waiting time.Time) {
	t.Helper()
	deadline := waiting.Add(gbLateHookDelay - time.Second)
	for time.Now().Before(deadline) {
		resp := shellAPI(t, srv, "getMediaList", "app", "rtp", "stream", gbPlayStream)
		rows, _ := resp["data"].([]any)
		ready := map[string]bool{}
		for _, item := range rows {
			row := item.(map[string]any)
			if n, _ := row["readerCount"].(float64); n > 0 {
				ready[row["schema"].(string)] = true
			}
		}
		if ready["rtsp"] && ready["rtmp"] {
			t.Logf("新 RTSP/RTMP 真实读者均已登记，回调开始后 %s", time.Since(waiting))
			return
		}
		<-time.After(50 * time.Millisecond)
	}
	t.Fatal("测试前提不成立：新读者没有在 Hook 返回前建立")
}

// gbVerifyLateReaders 要求两个播放器完整解码到目标时长，确保回调返回后仍有真实视频。
func gbVerifyLateReaders(t *testing.T, srv harness.Server, result <-chan gbLateResult) {
	t.Helper()
	for range 2 {
		select {
		case r := <-result:
			var frames int
			for _, line := range strings.Split(r.output, "\n") {
				if v, ok := strings.CutPrefix(line, "frame="); ok {
					n, err := strconv.Atoi(strings.TrimSpace(v))
					if err == nil {
						frames = max(frames, n)
					}
				}
			}
			t.Logf("%s 最终实际解码 %d 帧，进程结果 %v", r.proto, frames, r.err)
			if r.err != nil || frames < 110 {
				t.Errorf("%s 回调返回后未保持8秒正常解码，frames=%d err=%v", r.proto, frames, r.err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("播放器等待超时")
		}
	}
	resp := shellAPI(t, srv, "getRtpInfo", "stream_id", gbPlayStream)
	t.Logf("迟到回调后的国标来源状态 %v", resp["exist"])
	if resp["exist"] != true {
		t.Error(fmt.Sprintf("国标源被误停: %v", resp))
	}
}

// gbWaitSecondNoneReaderClose 两位新观众离开后的下一次无人回调必须真正停流。
func gbWaitSecondNoneReaderClose(t *testing.T, srv harness.Server, h *harness.HookServer) {
	t.Helper()
	if _, err := h.WaitFor(muxerNoneReaderHook, 2, gbPlayWait); err != nil {
		t.Fatal("最后观看者离开后未再次发送无人回调", err)
	}
	deadline := time.Now().Add(gbLateHookDelay + 3*time.Second)
	for time.Now().Before(deadline) {
		if info := shellAPI(t, srv, "getRtpInfo", "stream_id", gbPlayStream); info["exist"] == false {
			if got := len(h.Records()); got != 2 {
				t.Fatalf("无人观看回调次数 %d，期望两次", got)
			}
			t.Log("两名新观众全部离开后，第二次无人回调正常关流")
			return
		}
		<-time.After(50 * time.Millisecond)
	}
	t.Fatal("无人观看的国标 RTP 收流未正常关闭")
}
