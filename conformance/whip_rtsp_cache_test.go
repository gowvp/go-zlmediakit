package conformance

import (
	"bytes"
	"context"
	"os/exec"
	"regexp"
	"strconv"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// 每个 GOP 持续三秒。第 18、108 帧都在黑色 GOP 内，下一个关键帧是白色。
	whipCacheGOP  = 45
	whipCacheJoin = 18
	// 连续检查五帧，防止只发出一张缓存图或重复时间戳也能通过。
	whipCacheFrames = 5
	whipCachePixels = 320 * 240
)

// TestWHIPRTSPCache 验证首播与零读者后复接的首帧。直通时回放已有关键帧，关闭直通且按需输出时等下个关键帧。
func TestWHIPRTSPCache(t *testing.T) {
	requireWHIPMuxer(t)
	for _, mode := range []string{"default", "global", "hook", "remux"} {
		t.Run(mode, func(t *testing.T) {
			cfg := harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1")}}
			switch mode {
			case "global", "remux":
				cfg.ExtraOverlays = append(cfg.ExtraOverlays, hlsOverlay("protocol", "rtsp_demand", "1"))
				if mode == "remux" {
					cfg.ExtraOverlays = append(cfg.ExtraOverlays, hlsOverlay("rtsp", "directProxy", "0"))
				}
			case "hook":
				cfg.Hook = harness.StartHookServer(t)
				cfg.HookNames = []string{"on_publish"}
				cfg.Hook.SetHandler(whipPublish, harness.HookHandler{Body: []byte(`{"code":0,"rtsp_demand":1}`)})
			}
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestWHIPRTSPCache_" + mode, Mutates: "同一路 WHIP 推流先后接入两个 RTSP 客户端", Start: cfg})
			c.Doc("首播和复接的首帧灰度", func(srv harness.Server) (any, error) {
				return whipCacheRead(t, srv, cfg.Hook), nil
			})
		})
	}
}

// whipCacheRead 每三秒切换一次画面，两次都在黑色 GOP 中段接入，从而区分已有关键帧和未来的白色关键帧。
func whipCacheRead(t *testing.T, srv harness.Server, hook *harness.HookServer) []int {
	t.Helper()
	const name = "whip_cache"
	wait := whipRTSPStart(t, name, []string{"-v", "error", "-re", "-f", "lavfi", "-i", "color=black:s=320x240:r=15,drawbox=color=white:t=fill:enable='gte(mod(t,6),3)'",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-c:v", "libx264", "-threads", "1", "-profile:v", "baseline", "-bf", "0", "-g", strconv.Itoa(whipCacheGOP), "-sc_threshold", "0",
		"-pix_fmt", "yuv420p", "-preset", "ultrafast", "-c:a", "libopus", "-ar", "48000", "-ac", "2", "-t", "14", "-f", "whip", srv.HTTPBaseURL() + whipURL + name})
	whipRTSPOnline(t, srv, name, true)
	if hook != nil {
		hlsMustRecords(t, hook, whipPublish, 1)
	}
	var gray []int
	for _, start := range []int{0, 2 * whipCacheGOP} {
		var count float64
		shellWaitFor(t, "零读者且处于黑色 GOP", func() bool {
			m := shellAPI(t, srv, "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", name)
			tracks, ok := m["tracks"].([]any)
			if !ok {
				return false
			}
			count, ok = lossTrack(tracks, 0)["frames"].(float64)
			return ok && count >= float64(start+whipCacheJoin) && m["readerCount"] == float64(0)
		})
		if count >= float64(start+whipCacheGOP) {
			t.Fatalf("接入过晚，已经收到 %.0f 帧", count)
		}
		t.Logf("第 %.0f 帧接入", count)
		gray = append(gray, whipCacheDecode(t, srv, name))
	}
	wait()
	whipRTSPOnline(t, srv, name, false)
	return gray
}

// whipCacheDecode 从实际解码输出取灰度，按 showinfo 记录的原始 PTS 检查时序，不依赖封装器补帧。
func whipCacheDecode(t *testing.T, srv harness.Server, name string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), whipRTSPWait)
	defer cancel()
	url := "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/" + name
	cmd := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-nostats", "-analyzeduration", "500000", "-rtsp_transport", "tcp", "-i", url,
		"-map", "0:v", "-frames:v", strconv.Itoa(whipCacheFrames), "-an", "-vf", "showinfo", "-fps_mode", "passthrough", "-f", "rawvideo", "-pix_fmt", "gray", "pipe:1")
	var log bytes.Buffer
	cmd.Stderr = &log
	data, err := cmd.Output()
	if err != nil || bytes.Contains(log.Bytes(), []byte("non-existing PPS")) || len(data) != whipCacheFrames*whipCachePixels {
		t.Errorf("解码失败 %v，输出 %d 字节，日志 %.600s", err, len(data), log.String())
	}
	if len(data) < whipCachePixels {
		return -1
	}
	matches := regexp.MustCompile(`n:\s*\d+\s+pts:\s*(-?\d+)`).FindAllStringSubmatch(log.String(), whipCacheFrames)
	if len(matches) != whipCacheFrames {
		t.Fatalf("视频时间戳不足 %v", matches)
	}
	var prev int64
	for i, m := range matches {
		stamp, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil || i > 0 && stamp <= prev {
			t.Fatalf("时间戳异常 %v %v", matches, err)
		}
		prev = stamp
	}
	gray := int(data[whipCachePixels/2])
	t.Logf("首帧灰度 %d，视频 PTS %v", gray, matches)
	return gray
}
