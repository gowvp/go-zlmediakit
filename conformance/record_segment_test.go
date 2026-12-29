package conformance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

const (
	// 默认 x264 在每 250 帧产生新关键帧，首片要覆盖 16 秒以上。
	segmentFrames = 250
	// 该样片为 256×144 的 YUV420，按固定大小切帧后独立比对。
	segmentPixels = 256 * 144 * 3 / 2
	// 每包 AAC-LC 解码成 1024 个单声道采样。
	segmentSamples = 1024
	// 视频 250 帧共 16.67s，真实 44.1kHz 音轨至少需覆盖 16.5 秒。
	segmentMinAAC = 711
	// 8kHz 补音每包覆盖 128ms，首片固定 130 包。
	segmentMutePackets = 130
)

// TestRecordSegment 同步保存回推端和第一个完整 TS，避免跨编码器线程比较有损压缩后的像素。
func TestRecordSegment(t *testing.T) {
	harness.RequireFFmpeg(t)
	opts := append(harness.FFmpegOverlays(t), hlsOverlay("hls", "segDur", "1"))
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "回推并读取完整 TS 首片", Start: harness.StartOptions{ExtraOverlays: opts}})
	c.Doc("默认转码首片", func(srv harness.Server) (any, error) {
		return recordSegment(t, srv, false)
	})
}

// checkSegmentPlayback 多收十帧让首个 GOP 的重排帧全部输出。按同源视频比较，保留两端实际音轨。
func checkSegmentPlayback(t *testing.T, srv harness.Server, dst string, mute bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hlsPollTimeout)
	defer cancel()
	live := filepath.Join(t.TempDir(), "live.flv")
	args := []string{"-v", "error", "-i", dst, "-map", "0", "-c", "copy", "-frames:v", "260", live}
	if out, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("实收 RTMP %v %s", err, out)
	}
	root := hlsRootDir + "/live/" + recordLiveStream + "/"
	index := hlsWaitFile(t, srv, root+"hls.m3u8", func(s string) bool { return strings.Contains(s, ".ts") })
	var name string
	for line := range strings.SplitSeq(index, "\n") {
		line, _, _ = strings.Cut(line, "?")
		if strings.HasSuffix(line, ".ts") && filepath.IsLocal(line) {
			name = line
			break
		}
	}
	if name == "" {
		t.Fatalf("没有首片 %q", index)
	}
	file := filepath.Join(t.TempDir(), "segment.ts")
	if err := srv.CopyFrom(ctx, root+name, file); err != nil {
		t.Fatal(err)
	}
	a := segmentVideo(t, live)
	b := segmentVideo(t, file)
	if len(a) < segmentFrames || len(b) != segmentFrames || !slices.Equal(a[:segmentFrames], b) {
		t.Fatalf("首片与同源回推画面不同 RTMP=%d TS=%d", len(a), len(b))
	}
	segmentAudio(t, live, false)
	segmentAudio(t, file, mute)
}

// segmentOutput 分开读取输出和错误。即使 FFmpeg 返回成功，也不接受解码错误。
func segmentOutput(t *testing.T, file string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hlsPollTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", append([]string{"-v", "error", "-xerror", "-threads", "1", "-i", file}, args...)...)
	var diag bytes.Buffer
	cmd.Stderr = &diag
	out, err := cmd.Output()
	if err != nil || diag.Len() != 0 {
		t.Fatalf("%s 实解失败 %v %s", file, err, diag.String())
	}
	return out
}

// segmentVideo 线性计算每帧摘要。禁用自动补帧和丢帧，让包数相同但内容不同的情况可见。
func segmentVideo(t *testing.T, file string) [][32]byte {
	t.Helper()
	raw := segmentOutput(t, file, "-map", "0:v", "-fps_mode", "passthrough", "-pix_fmt", "yuv420p", "-f", "rawvideo", "-")
	if len(raw)%segmentPixels != 0 {
		t.Fatalf("视频末帧不完整 %d", len(raw))
	}
	frames := make([][32]byte, 0, len(raw)/segmentPixels)
	for len(raw) > 0 {
		frames = append(frames, sha256.Sum256(raw[:segmentPixels]))
		raw = raw[segmentPixels:]
	}
	t.Logf("%s 解码 %d 帧，逐帧摘要 %x", filepath.Base(file), len(frames), frames)
	return frames
}

// segmentAudio 从原始 PCM 核对采样数和峰值，防止把 8kHz 补静音当成真实 44.1kHz 音频。
func segmentAudio(t *testing.T, file string, mute bool) {
	t.Helper()
	m, err := probe.Run(t.Context(), file, probe.Options{})
	if err != nil {
		t.Fatal(err)
	}
	a, v := muteFirstIndex(m, "audio"), muteFirstIndex(m, "video")
	if a < 0 || v < 0 || m.Streams[v].Width != 256 || m.Streams[v].Height != 144 || m.Streams[a].Channels != 1 {
		t.Fatalf("双轨参数错误 %v", m.Streams)
	}
	count := 0
	for _, p := range m.Packets {
		if p.Stream == a {
			count++
		}
	}
	pcm := segmentOutput(t, file, "-map", "0:a", "-f", "s16le", "-")
	peak := 0
	// 每个文件最多约 80 万个单声道样点，单次 O(n) 检查全段音量。
	for i := 0; i < len(pcm); i += 2 {
		x := int(int16(binary.LittleEndian.Uint16(pcm[i:])))
		peak = max(peak, x, -x)
	}
	rate := m.Streams[a].SampleRate
	t.Logf("%s AAC %dHz %d 包 %d 样点 峰值 %d", filepath.Base(file), rate, count, len(pcm)/2, peak)
	if len(pcm) != count*segmentSamples*2 || count == 0 {
		t.Fatalf("AAC 解码样点数和包数不符")
	}
	if mute {
		if rate != 8000 || count != segmentMutePackets || peak > muteQuietPeak {
			t.Fatal("实际静音轨不符合 128ms 补音规则")
		}
		return
	}
	if rate != 44100 || peak <= muteQuietPeak || count < segmentMinAAC {
		t.Fatal("真实音轨丢失或被替换")
	}
}

// TestRecordSegmentWaitAudio 只延长音轨等待时间。若首帧到来时还没有真实 AAC，仍应等音频，不能直接补静音。
func TestRecordSegmentWaitAudio(t *testing.T) {
	harness.RequireFFmpeg(t)
	opts := append(harness.FFmpegOverlays(t), hlsOverlay("hls", "segDur", "1"), hlsOverlay("general", "wait_audio_track_data_ms", "10000"))
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: opts})
	if _, err := recordSegment(t, srv, true); err != nil {
		t.Fatal(err)
	}
}

// recordSegment 复用原始 15 fps 来源、默认转码与关闭顺序，保证对照只改一个配置。
func recordSegment(t *testing.T, srv harness.Server, wait bool) (any, error) {
	t.Helper()
	if err := installSegmentSource(t, srv); err != nil {
		return nil, err
	}
	dst := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/" + recordLiveStream
	add := taskAPI(t, srv, "addFFmpegSource", "src_url", srv.WorkDir()+"/fixture/source.mp4", "dst_url", dst, "timeout_ms", "8000", "enable_hls", "1", "enable_mp4", "0")
	key := add["data"].(map[string]any)["key"].(string)
	info := taskAPI(t, srv, "getMediaInfo")
	if info["isRecordingHLS"] != true || info["originTypeStr"] != "ffmpeg_pull" {
		t.Fatalf("回推状态不符 %v", info)
	}
	t.Logf("回推轨道 %v", info["tracks"])
	mute := false
	for _, track := range info["tracks"].([]any) {
		a := track.(map[string]any)
		if a["sample_rate"] == float64(8000) && a["ready"] == true {
			mute = true
		}
	}
	if wait && mute {
		t.Fatal("延长音频等待后仍然只有补音轨")
	}
	checkSegmentPlayback(t, srv, dst, mute)
	del := taskAPI(t, srv, "delFFmpegSource", "key", key)
	waitRecordSource(t, srv, recordLiveStream, "rtmp", false)
	return []any{add["code"], info["isRecordingHLS"], info["originTypeStr"], segmentFrames, del}, nil
}

// installSegmentSource 复现原始源的编码参数，固定线程数以便在同版本 FFmpeg 上复算文件摘要。
func installSegmentSource(t *testing.T, srv harness.Server) error {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "fixture")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	src := filepath.Join(dir, "source.mp4")
	args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=size=256x144:rate=15", "-f", "lavfi", "-i", "sine=sample_rate=44100", "-t", "25", "-c:v", "libx264", "-preset", "ultrafast", "-g", "15", "-threads:v", "4", "-c:a", "aac", src}
	if out, err := exec.CommandContext(t.Context(), "ffmpeg", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("生成固定来源 %w %s", err, out)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	t.Logf("15fps 25 秒源 SHA256=%x", sha256.Sum256(data))
	if err := harness.InstallFixture(t.Context(), srv, dir); err != nil {
		return err
	}
	return nil
}
