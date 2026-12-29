package conformance

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

const (
	// 每路实解两个 GOP，覆盖 IDR 和后续的 P 帧。
	sliceFrames = 30
	// 音视频各自起始和结束的采样边界允许差两帧，15 fps 下约 134 毫秒。
	sliceSkewMS = 134
	// 真实测试图两条扫描线各有至少 40 个红色和蓝色像素，留出色彩转换余量。
	sliceMinPixels = 10
	// 只观察视频实际呈现的前六帧，包含首帧。固定官方低延迟模式每秒只能呈现一张残缺的关键帧。
	sliceWatch = `(() => {
  const v = document.getElementById("video"), canvas = document.createElement("canvas")
  canvas.width = 320
  canvas.height = 240
  const ctx = canvas.getContext("2d", {willReadFrequently: true})
  const rows = window.sliceRows = []
  function sample() {
    ctx.drawImage(v, 0, 0)
    const row = []
    for (const y of [40, 200]) {
      const p = ctx.getImageData(0, y, 320, 1).data
      let red = 0, blue = 0
      for (let i=0; i<p.length; i+=4) {
        if (p[i] > Math.max(p[i+1],p[i+2])+40) red++
        if (p[i+2] > Math.max(p[i],p[i+1])+40) blue++
      }
      row.push(red, blue)
    }
    rows.push(row)
    if (rows.length < 6) v.requestVideoFrameCallback(sample)
  }
  v.requestVideoFrameCallback(sample)
  document.querySelector('button[onclick="start()"]').click()
})()`
)

// TestWebRTCPreviewSlices 复现真实配置下 RTMP 发布、RTSP 拉流和浏览器预览，编码器保留默认切片策略。
func TestWebRTCPreviewSlices(t *testing.T) {
	chromePath(t)
	harness.RequireFFmpeg(t)
	c := previewSetup(t)
	s := c.Server()
	_, camera := proxyCamera(t, s, "rtmp")
	remove := addPreviewProxy(t, c, "rtsp://127.0.0.1:{{rtsp.port}}/live/camerartmp")
	b := previewBrowser(t, c)
	for _, phase := range []string{"start", "reconnect"} {
		b.eval(t, sliceWatch, nil)
		if phase == "start" {
			checkSliceSources(t, c)
		}
		checkSliceBrowser(t, c, b, phase)
		stopPreview(t, b)
	}
	remove()
	if err := camera.Stop(); err != nil {
		t.Fatal(err)
	}
}

// checkSliceBrowser 只对比共同的协商结果。固定官方实测第一片就结束画面，Go 必须完整显示并连续解出非关键帧。
func checkSliceBrowser(t *testing.T, c *harness.Case, b *rtcChrome, phase string) {
	t.Helper()
	s := c.Server()
	oracle := s.Target() == harness.TargetOracle
	var stats struct {
		chromeStats
		Port              int
		Address, Protocol string
	}
	var rows [][4]int
	shellWaitFor(t, "连续呈现多切片画面", func() bool {
		b.eval(t, "window.sliceRows", &rows)
		b.eval(t, previewStats, &stats)
		return len(rows) == 6 && (oracle || stats.Frames >= chromeMinFrames)
	})
	b.capture(t, s.Target().String()+"-rtsp-slices-"+phase)
	t.Logf("%s 播放 %+v，逐帧上红蓝和下红蓝 %v", phase, stats, rows)
	if stats.State != "connected" || stats.Width != 320 || stats.Height != 240 || stats.Codec != "video/H264" || stats.Keys < 1 || stats.Port != s.Ports().RTCUDP || stats.Protocol != "udp" || stats.Address != "127.0.0.1" {
		t.Fatal("视频协商或选中的候选地址异常")
	}
	if (stats.Keys == stats.Frames) != oracle {
		t.Error("关键帧与后续帧比例不符")
	}
	for i, r := range rows {
		if min(r[0], r[1]) < sliceMinPixels || (oracle && (r[2] != 0 || r[3] != 0)) || (!oracle && min(r[2], r[3]) < sliceMinPixels) {
			t.Errorf("第 %d 帧上下色条异常 %v", i+1, r)
		}
	}
	whipDoc(c, phase, []any{stats.Codec, stats.Width, stats.Height, stats.Protocol})
}

// checkSliceSources 同时录制三路双轨视频，保留原编码和时间戳，避免转码掩盖损坏的切片。
func checkSliceSources(t *testing.T, c *harness.Case) {
	t.Helper()
	s := c.Server()
	rtsp := "rtsp://" + harness.ServerAddr(s, s.Ports().RTSP) + "/live/"
	urls := []string{"rtmp://" + harness.ServerAddr(s, s.Ports().RTMP) + "/live/camerartmp", rtsp + "camerartmp", rtsp + previewStream}
	ctx, cancel := context.WithTimeout(t.Context(), chromeTimeout)
	defer cancel()
	dir := t.TempDir()
	var jobs sync.WaitGroup
	paths := make([]string, len(urls))
	for i, url := range urls {
		args := []string{"-v", "error", "-nostdin"}
		if i > 0 {
			args = append(args, "-rtsp_transport", "tcp")
		}
		paths[i] = filepath.Join(dir, fmt.Sprintf("%d.mkv", i))
		args = append(args, "-i", url, "-map", "0:v", "-map", "0:a", "-frames:v", strconv.Itoa(sliceFrames), "-c", "copy", paths[i])
		jobs.Go(func() {
			if out, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput(); err != nil {
				t.Errorf("采集第 %d 路失败 %v %s", i+1, err, out)
			}
		})
	}
	jobs.Wait()
	for _, path := range paths {
		checkSliceTracks(t, ctx, path)
		decodeSliceColors(t, ctx, path)
	}
	whipDoc(c, "三路连续解码", []any{"h264", "aac", sliceFrames})
}

// checkSliceTracks 按每路约一百个音视频包核对双轨进度和每帧的 NAL 数，单切片样本不能冒充多切片。
func checkSliceTracks(t *testing.T, ctx context.Context, path string) {
	t.Helper()
	m, err := probe.Run(ctx, path, probe.Options{ShowData: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Streams) != 2 || m.Streams[0].Codec != "h264" || m.Streams[1].Codec != "aac" || m.Streams[0].Width != 320 || m.Streams[0].Height != 240 {
		t.Fatal(m.Streams)
	}
	var first, last, count [2]int64
	total := 0
	for _, p := range m.Packets {
		if !p.HasPTS || p.Stream < 0 || p.Stream > 1 {
			t.Fatal("轨道或 PTS 缺失")
		}
		if count[p.Stream] == 0 {
			first[p.Stream] = p.PTSMs
		}
		last[p.Stream] = p.PTSMs
		count[p.Stream]++
		if p.Stream != 0 {
			continue
		}
		slices := countVideoSlices(t, p.Data)
		if slices < 2 {
			t.Fatalf("视频第 %d 帧只有 %d 片", count[0], slices)
		}
		total += slices
	}
	skew := (last[0] - first[0]) - (last[1] - first[1])
	t.Logf("%s 视频/音频 %v，切片 %d，首尾时间戳 %v → %v，时长差 %d ms", filepath.Base(path), count, total, first, last, skew)
	if count[0] != sliceFrames || count[1] == 0 || skew < -sliceSkewMS || skew > sliceSkewMS || max(first[0], first[1])-min(first[0], first[1]) > sliceSkewMS {
		t.Fatal("音视频进度异常")
	}
}

// countVideoSlices 只数非 IDR 和 IDR 切片，避免把参数集和 SEI 当成图像数据。
func countVideoSlices(t *testing.T, data []byte) int {
	t.Helper()
	var nals h264.AVCC
	if err := nals.Unmarshal(data); err != nil {
		t.Fatal(err)
	}
	slices := 0
	for _, n := range nals {
		if len(n) > 0 && (n[0]&31 == 1 || n[0]&31 == 5) {
			slices++
		}
	}
	return slices
}

// decodeSliceColors 让 FFmpeg 严格解码音视频，逐帧检查 320×240 测试图的上下两行，防止中段花屏被首帧掩盖。
func decodeSliceColors(t *testing.T, ctx context.Context, path string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-nostdin", "-xerror", "-i", path, "-map", "0:v", "-pix_fmt", "rgb24", "-fps_mode", "passthrough", "-f", "rawvideo", "-", "-map", "0:a", "-f", "null", "-")
	raw, err := cmd.Output()
	const stride = 320 * 3
	const frame = stride * 240
	if err != nil || len(raw) != frame*sliceFrames {
		t.Fatalf("解码 %s 实得 %d 字节 %v", path, len(raw), err)
	}
	var colors [sliceFrames][2]int
	for i := range colors {
		for j, y := range []int{40, 200} {
			start := i*frame + y*stride
			colors[i][j] = sliceColorCount(raw[start : start+stride])
			if colors[i][j] < sliceMinPixels {
				t.Errorf("%s 第 %d 帧第 %d 行缺少彩色图案", path, i+1, y)
			}
		}
	}
	t.Logf("%s 上下彩色像素 %v", filepath.Base(path), colors)
}

// sliceColorCount 遍历一行 320 个 RGB 像素，排除灰阶和绿色填充，便于和逐帧解码结果对照。
func sliceColorCount(raw []byte) int {
	n := 0
	for i := 0; i < len(raw); i += 3 {
		r, g, b := int(raw[i]), int(raw[i+1]), int(raw[i+2])
		if max(r, g, b)-min(r, g, b) > 40 && g < max(r, b) {
			n++
		}
	}
	return n
}
