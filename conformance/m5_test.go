package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// m5Cycle 是国标样片两秒内的完整帧数，至少一轮才能检查跨关键帧的播放顺序。
	m5Cycle = 30
	// m5Wait 给真实播放器留出起播、切片和解码的时间。
	m5Wait = 20 * time.Second
	// m5ProxyDir 是代理流的专属录制目录，删除检查只针对隔离服务里的这一路。
	m5ProxyDir = "record/live/owl12/"
)

// m5Frames 对完整解码后的画面计算逐帧摘要，排除各协议时间基和采样起点差异。
func m5Frames(ctx context.Context, name, url string) ([]string, error) {
	// 保留原始时间，避免 FFmpeg 自动换算播放起点时把 RTSP 第二帧移到首帧之前。
	args := []string{"-v", "error", "-copyts", "-xerror", "-threads", "1", "-analyzeduration", "500000"}
	if name == "rtsp" {
		args = append(args, "-rtsp_transport", "tcp")
	}
	args = append(args, "-i", url, "-map", "0:v:0", "-frames:v", fmt.Sprint(m5Cycle), "-fps_mode", "passthrough", "-f", "framehash", "-")
	out, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%w %s", err, out)
	}
	var hashes []string
	// 只解析一轮画面的 30 行和固定的文件头。
	for line := range strings.Lines(string(out)) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ",")
		if len(fields) != 6 {
			return nil, fmt.Errorf("逐帧摘要格式错误 %q", line)
		}
		hashes = append(hashes, strings.TrimSpace(fields[5]))
	}
	if len(hashes) != m5Cycle {
		return nil, fmt.Errorf("解码 %d 帧，期望 %d 帧", len(hashes), m5Cycle)
	}
	return hashes, nil
}

// TestM5GBSequence 用同一段循环 PS 同时播放四路，要求每一路完整解码出原片的一轮连续画面。
func TestM5GBSequence(t *testing.T) {
	harness.RequireFFmpeg(t)
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target.External() {
		t.Skip("需要在独立服务上开关国标监听端口")
	}
	packets := gbPSPackets(t)
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("protocol", "hls_save_path", "./www"), hlsOverlay("hls", "segDur", "1"),
	}})
	reply := shellAPI(t, srv, "openRtpServer", "stream_id", gbPlayStream, "port", "0")
	port, ok := reply["port"].(float64)
	if !ok || port <= 0 {
		t.Fatalf("国标监听失败 %v", reply)
	}
	stop := gbPush(t, "udp", int(port), packets)
	t.Cleanup(stop)
	shellWaitFor(t, "国标 HLS 首片", func() bool {
		return shellAPI(t, srv, "isMediaOnline", "schema", "hls", "app", "rtp", "stream", gbPlayStream, "vhost", "__defaultVhost__")["online"] == true
	})
	ctx, cancel := context.WithTimeout(t.Context(), m5Wait)
	defer cancel()
	src, err := m5Frames(ctx, "source", "../testdata/media/h264_aac_nob.mp4")
	if err != nil {
		t.Fatal(err)
	}
	m5Compare(ctx, t, srv, src)
	stop()
	shellAPI(t, srv, "closeRtpServer", "stream_id", gbPlayStream)
	gbWaitSchemas(t, srv)
}

// m5Compare 对齐接入时刻对应的第一帧，其余 29 帧必须按原顺序完整出现。
func m5Compare(ctx context.Context, t *testing.T, srv harness.Server, src []string) {
	urls := gbPlaybackURLs(srv)
	var wg sync.WaitGroup
	// 四个真实读者并行，使用同一份原片校验。
	for _, name := range []string{"rtsp", "rtmp", "hls", "http-flv"} {
		wg.Go(func() {
			got, err := m5Frames(ctx, name, urls[name])
			if err != nil {
				t.Errorf("%s 解码失败 %v", name, err)
				return
			}
			start := slices.Index(src, got[0])
			if start < 0 || !slices.Equal(got, slices.Concat(src[start:], src[:start])) {
				t.Errorf("%s 从原片第 %d 帧起，画面序列不一致", name, start)
				return
			}
			t.Logf("%s 起点 %d，连续 %d 帧与原片一致", name, start, len(got))
		})
	}
	wg.Wait()
}

// m5PreviewName 为两种官方镜像分别保存 Server 头中的构建时间，Go 版仍按默认 amd64 金样逐字核对。
func m5PreviewName(t *testing.T) string {
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target == harness.TargetOracle && harness.OraclePlatform() == "linux/arm64" {
		return t.Name() + "_arm64"
	}
	return t.Name()
}

// TestM5RecordPreview 使用实际客户端的 POST 参数，先等分段回调，再回放、截图、预览和删除。
func TestM5RecordPreview(t *testing.T) {
	harness.RequireFFmpeg(t)
	h := harness.StartHookServer(t)
	overlays := append(harness.FFmpegOverlays(t), hlsOverlay("protocol", "enable_hls", "0"),
		hlsOverlay("protocol", "enable_hls_fmp4", "1"), hlsOverlay("protocol", "hls_save_path", "./www"),
		hlsOverlay("protocol", "mp4_max_second", "2"), hlsOverlay("hls", "segDur", "1"))
	c := harness.NewCase(t, harness.CaseOptions{Name: m5PreviewName(t), NeedsLocal: true, Mutates: "拉流、录制、截图并删除本用例生成的录像", Start: harness.StartOptions{
		Hook: h, HookNames: []string{"on_record_mp4"}, ExtraOverlays: overlays,
	}})
	srv := c.Server()
	proxyCamera(t, srv, "rtmp")
	// 提前录制源流作为隔离样本，避免预览读到缓存时源流还没等到首个关键帧。
	recordLiveControl(t, srv, "camerartmp", "1", "startRecord")
	proxy := map[string]any{
		"app": "live", "stream": "owl12", "vhost": "__defaultVhost__", "url": "rtmp://127.0.0.1:{{rtmp.port}}/live/camerartmp",
		"retry_count": 3, "rtp_type": 0, "timeout_sec": 10, "enable_hls_fmp4": true, "enable_audio": true,
		"enable_rtsp": true, "enable_rtmp": true, "add_mute_audio": true, "auto_close": true,
	}
	owlCheck(t, c, owlPost(t, "addStreamProxy", proxy))
	waitTracksReady(t, srv, "owl12")
	rec := map[string]any{"vhost": "__defaultVhost__", "type": 1, "app": "live", "stream": "owl12"}
	owlCheck(t, c, owlPost(t, "startRecord", rec))
	recordLiveControl(t, srv, "owl12", "1", "on")
	path := m5Clip(t, srv, h, m5ProxyDir)
	owlClientSnapshot(t, c)
	m5Decode(t, "HLS-fMP4", srv.HTTPBaseURL()+"/live/owl12/hls.fmp4.m3u8")
	owlCheck(t, c, owlPost(t, "stopRecord", rec))
	recordLiveControl(t, srv, "owl12", "1", "off")
	recordLiveControl(t, srv, "camerartmp", "1", "stopRecord")
	sibling := m5Clip(t, srv, h, "record/live/camerartmp/")
	m5Delete(t, c, path, sibling)
	owlCheck(t, c, owlPost(t, "close_streams", map[string]any{"app": "live", "stream": "owl12", "force": true}))
	shellWaitFor(t, "代理下线", func() bool { return !streamOnline(srv, "owl12") })
}

// m5Clip 按回调相对地址找到同一流的成片，校验大小并完整解码。
func m5Clip(t *testing.T, srv harness.Server, h *harness.HookServer, prefix string) string {
	t.Helper()
	until := time.Now().Add(m5Wait)
	// 两路每两秒分段，按收到的回调顺序检查，最多等待一个预览窗口。
	for i := 1; time.Now().Before(until); i++ {
		calls, err := h.WaitFor(recordHookPath, i, time.Until(until))
		if err != nil {
			t.Fatal(err)
		}
		var info struct {
			URL      string
			Size     int64   `json:"file_size"`
			Duration float64 `json:"time_len"`
		}
		if err := json.Unmarshal(calls[i-1].Body, &info); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(info.URL, prefix) {
			continue
		}
		if !filepath.IsLocal(info.URL) || recordFileRE.FindString(info.URL) != strings.TrimPrefix(info.URL, prefix) || info.Size <= 0 || info.Duration <= 0 {
			t.Fatalf("异常录像回调 %+v", info)
		}
		remote := recordRootDir + "/" + info.URL
		t.Logf("on_record_mp4 %s %d 字节 %.3fs", info.URL, info.Size, info.Duration)
		m5Decode(t, "录像", checkRecordDecode(t, srv, remote, info.Size))
		return remote
	}
	t.Fatalf("没有收到 %s 的分段回调", prefix)
	return ""
}

// m5Decode 分别统计实际解出的音视频，防止只凭轨道声明判断播放成功。
func m5Decode(t *testing.T, name, url string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), m5Wait)
	defer cancel()
	raw, err := gbProbe(ctx, name, url)
	if err != nil {
		t.Fatal(err)
	}
	var doc gbSample
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var video, audio bool
	for _, stream := range doc.Streams {
		video = video || stream.Codec == "h264"
		audio = audio || stream.Codec == "aac" && stream.Rate == "44100" && stream.Channels == 1
	}
	var v, a int
	var first, last float64
	// 只取前 1.5 秒的两条轨道，约 90 帧。
	for _, f := range doc.Frames {
		if f.Kind == "video" && f.Width == 320 && f.Height == 240 {
			if v == 0 {
				first = f.Time
			}
			v++
			last = f.Time
		}
		if f.Kind == "audio" && f.Samples > 0 {
			a++
		}
	}
	t.Logf("%s 320x240 视频 %d 帧 %.3fs，音频 %d 帧，轨道 %v", name, v, last-first, a, doc.Streams)
	if v < flvVideoFrames || a == 0 || last <= first || !video || !audio {
		t.Fatalf("%s 双轨不完整", name)
	}
}

// m5Delete 先用错误密钥确认成片还在，再按流删除并复播另一条录像，检查跨流隔离。
func m5Delete(t *testing.T, c *harness.Case, path, sibling string) {
	t.Helper()
	srv := c.Server()
	args := map[string]any{"app": "live", "stream": "owl12", "vhost": "__defaultVhost__", "secret": "wrong"}
	req := owlPost(t, "deleteRecordDirectory", args)
	resp := c.HTTP(req, snapParamsRules()...)
	if code, ok := resp.JSONString("code"); !ok || code != "-100" {
		t.Fatalf("错误密钥未被拒绝 %s", resp.Body)
	}
	checkRecordDecode(t, srv, path, 0)
	delete(args, "secret")
	rules := append(snapParamsRules(), recordPathRule(), ignoredNumberBodyLengthRule("录像根目录长度取决于运行环境"))
	resp = c.HTTP(owlPost(t, "deleteRecordDirectory", args), rules...)
	if code, ok := resp.JSONString("code"); !ok || code != "0" {
		t.Fatalf("删除失败 %s", resp.Body)
	}
	err := srv.CopyFrom(t.Context(), recordRootDir+"/"+m5ProxyDir, filepath.Join(t.TempDir(), "removed"))
	if !errors.Is(err, harness.ErrRemoteNotExist) {
		t.Fatalf("删除后目录未消失 %v", err)
	}
	checkRecordDecode(t, srv, sibling, 0)
}
