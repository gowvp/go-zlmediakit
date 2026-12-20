package conformance

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/flv"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

const (
	// 排序后应先红后蓝，显式分号列表用反序检查是否遵循调用方顺序。
	redPath     = "seq/d/01/red.mp4"
	bluePath    = "seq/d/02.mp4"
	reverseList = bluePath + ";" + redPath
)

// installSequence 制作两个颜色不同的双轨片段，额外保留带初始化段和不带初始化段的分片文件。
func installSequence(t *testing.T, srv harness.Server) {
	root := t.TempDir()
	for _, dir := range []string{"seq/d/01", "seq/empty"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for path, color := range map[string]string{bluePath: "blue", redPath: "red", "seq/frag.mp4": "red", "seq/initial.mp4": "red"} {
		args := []string{"-v", "error", "-f", "lavfi", "-i", "color=c=" + color + ":s=160x120:r=10:d=1", "-f", "lavfi", "-i", "sine=sample_rate=48000:duration=1", "-c:v", "libx264", "-g", "5", "-bf", "0", "-c:a", "aac"}
		if path == "seq/initial.mp4" {
			args = append(args, "-movflags", "frag_keyframe")
		} else if path == "seq/frag.mp4" {
			args = append(args, "-movflags", "frag_keyframe+empty_moov+default_base_moof")
		}
		if out, err := exec.CommandContext(t.Context(), "ffmpeg", append(args, filepath.Join(root, path))...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	b, err := os.ReadFile(filepath.Join(root, "seq/frag.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	i := bytes.Index(b, []byte("moof")) - 4
	if i < 0 {
		t.Fatal("缺少分片")
	}
	for name, data := range map[string][]byte{"seq/noinit.mp4": b[i:], "seq/bad.mp4": b[:48], "seq/d/.hidden.mp4": b[:48], "seq/d/note": b[:48]} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := harness.InstallFixture(t.Context(), srv, filepath.Join(root, "seq")); err != nil {
		t.Fatal(err)
	}
}

// sequenceAPI 让控制和加载共用 HTTP-FLV 接收端对应的同一条流。
func sequenceAPI(t *testing.T, srv harness.Server, name string, kv ...string) map[string]any {
	args := []string{"vhost", "__defaultVhost__", "app", "live", "stream", "flv41", "schema", "rtmp"}
	return shellAPI(t, srv, name, append(args, kv...)...)
}

// TestMP4Sequence 通过同一个真实 HTTP-FLV 接收端检查扫描顺序、实际画面、循环及异常返回。
func TestMP4Sequence(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{{Section: "record", Key: "sampleMS", Value: "100"}}})
	installSequence(t, srv)
	sequenceErrors(t, srv)
	t.Run("seek", func(t *testing.T) { checkSequenceSeek(t, srv) })
	for _, tc := range []struct {
		path     string
		duration int
		colors   string
	}{
		{redPath, 1000, "RRRRRRRRRR"}, {"seq/frag.mp4", 1002, "RRRRRRRRRR"},
		{"seq/d", 2000, "RRRRRRRRRRBBBBBBBBBBRRR"}, {reverseList, 2000, "BBBBBBBBBBRRRRRRRRRRBBB"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			m := sequenceAPI(t, srv, "loadMP4File", "file_path", tc.path, "file_repeat", "1", "enable_hls", "0")
			t.Log(tc.path, m)
			if m["code"] != float64(0) {
				t.Fatal(m)
			}
			defer stopSequence(t, srv)
			if m["data"].(map[string]any)["duration_ms"] != float64(tc.duration) {
				t.Errorf("时长 %v", m)
			}
			if m = sequenceAPI(t, srv, "setRecordSpeed", "speed", "2"); m["code"] != float64(0) {
				t.Fatal(m)
			}
			b, dts := sequenceFrames(t, srv, len(tc.colors))
			sequenceTimes(t, dts, tc.path == "seq/frag.mp4")
			if got := sequenceColors(t, b); got != tc.colors {
				t.Fatalf("画面 %s，期望 %s", got, tc.colors)
			}
		})
	}
}

// sequenceTimes 按帧对照原始时间戳，完整列表回环后应回到零。
func sequenceTimes(t *testing.T, dts []uint32, fragmented bool) {
	for i, ts := range dts {
		expected := uint32(i % 20 * 100)
		// 空电影头分片的首个视频样本比普通 MP4 多出 AAC 编码延迟。
		if fragmented && i > 0 {
			expected += 21
		}
		if ts != expected {
			t.Fatalf("帧 %d DTS %d，期望 %d", i, ts, expected)
		}
	}
}

// checkSequenceSeek 在首段刚开始就跳到第二段，允许首个缓存关键帧先到达。
func checkSequenceSeek(t *testing.T, srv harness.Server) {
	m := sequenceAPI(t, srv, "loadMP4File", "file_path", "seq/d", "enable_hls", "0", "file_repeat", "1")
	if m["code"] != float64(0) {
		t.Fatal(m)
	}
	defer stopSequence(t, srv)
	if m = sequenceAPI(t, srv, "seekRecordStamp", "stamp", "2000"); m["msg"] != "seek failed" {
		t.Error(m)
	}
	if m = sequenceAPI(t, srv, "seekRecordStamp", "stamp", "1000"); m["code"] != float64(0) {
		t.Fatal(m)
	}
	b, stamps := sequenceFrames(t, srv, 6)
	if !slices.Contains(stamps[:2], uint32(1000)) {
		t.Errorf("跳转后没有第二段的首帧 %v", stamps)
	}
	if got := sequenceColors(t, b); !strings.HasSuffix(got, "BBBBB") {
		t.Errorf("跳转后画面 %s", got)
	}
}

// sequenceErrors 按官方镜像的错误文本检查失败路径，部分加载失败时不应发布流。
func sequenceErrors(t *testing.T, srv harness.Server) {
	const reader = "function mov_reader_box, file /opt/media/ZLMediaKit/3rdpart/media-server/libmov/source/mov-reader.c, line "
	for path, want := range map[string]string{
		"seq/empty":                "Assertion failed: (!_demuxers.empty()), function openMP4, file /opt/media/ZLMediaKit/src/Record/MP4Demuxer.cpp, line 223.",
		bluePath + ";seq/lost.mp4": "打开文件失败:seq/lost.mp4",
		bluePath + ";seq/bad.mp4":  "Assertion failed: (pos2 - pos == box.size), " + reader + "345.",
		"seq/noinit.mp4":           "Assertion failed: (0 == r || mov_buffer_error(&mov->io)), " + reader + "342.",
	} {
		m := sequenceAPI(t, srv, "loadMP4File", "file_path", path)
		if m["code"] != float64(-400) || m["msg"] != want || streamOnline(srv, "flv41") {
			t.Errorf("%s: %v", path, m)
		}
	}
}

// stopSequence 强制停止后再允许下一次同名加载，避免复用旧流掩盖播放错误。
func stopSequence(t *testing.T, srv harness.Server) {
	m := sequenceAPI(t, srv, "close_streams", "force", "1")
	if m["count_closed"] != float64(1) {
		t.Error(m)
	}
	shellWaitFor(t, "注销", func() bool { return !streamOnline(srv, "flv41") })
}

// sequenceFrames 只保留完整标签，避免截断样本影响解码和时间戳对照。
func sequenceFrames(t *testing.T, srv harness.Server, count int) ([]byte, []uint32) {
	start := time.Now()
	var dts []uint32
	b, err := liveSample(t.Context(), srv, "http", "flv", func(r io.Reader) ([]byte, error) {
		var buf bytes.Buffer
		done := errors.New("采样完成")
		err := flv.ParseStream(io.TeeReader(io.LimitReader(r, flvSampleLimit), &buf), func(p *rtmp.Packet) error {
			if p.Type == rtmp.TypeVideo && !p.IsConfigFrame() {
				dts = append(dts, p.Timestamp)
			}
			if len(dts) == count {
				return done
			}
			return nil
		})
		if !errors.Is(err, done) {
			return nil, fmt.Errorf("视频帧不足 %d: %v", len(dts), err)
		}
		return buf.Bytes(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("耗时 %v，DTS %v", time.Since(start), dts)
	if count > 20 && (time.Since(start) < 700*time.Millisecond || time.Since(start) > 2*time.Second) {
		t.Error("双倍速用时异常")
	}
	return b, dts
}

// sequenceColors 把实际解码出的每帧缩小成单个像素，以红蓝通道大小区分两个片段。
func sequenceColors(t *testing.T, b []byte) string {
	tracks, err := flvProbe(t, b)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(tracks)
	video := slices.ContainsFunc(tracks, func(s harness.ProbeStream) bool { return s.CodecName == "h264" && s.Width == 160 && s.Height == 120 })
	audio := slices.ContainsFunc(tracks, func(s harness.ProbeStream) bool {
		return s.CodecName == "aac" && s.SampleRate == 48000 && s.Channels == 1
	})
	if len(tracks) != 2 || !video || !audio {
		t.Fatal(tracks)
	}
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-i", "pipe:0", "-vf", "scale=1:1", "-fps_mode", "passthrough", "-f", "rawvideo", "-pix_fmt", "rgb24", "pipe:1")
	cmd.Stdin = bytes.NewReader(b)
	pix, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var colors strings.Builder
	for len(pix) >= 3 {
		if pix[0] > pix[2] {
			colors.WriteByte('R')
		} else {
			colors.WriteByte('B')
		}
		pix = pix[3:]
	}
	t.Log(colors.String())
	return colors.String()
}

// TestMP4SamplePeriod 加载后修改配置，让先后启动的两路在不同的读样周期结束。
func TestMP4SamplePeriod(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{{Section: "record", Key: "sampleMS", Value: "1000"}}})
	vodFixture(t, srv)
	start := time.Now()
	for _, name := range []string{"slow", "fast"} {
		if name == "fast" {
			if m := shellAPI(t, srv, "setServerConfig", "record.sampleMS", "100"); m["code"] != float64(0) {
				t.Fatal(m)
			}
		}
		m := shellAPI(t, srv, "loadMP4File", "vhost", "__defaultVhost__", "app", "live", "stream", name, "file_path", vodDir+"clip.mp4", "speed", "20", "enable_hls", "0")
		if m["code"] != float64(0) {
			t.Fatal(m)
		}
		shellWaitFor(t, "登记 "+name, func() bool { return streamOnline(srv, name) })
	}
	shellWaitFor(t, "短周期结束", func() bool { return !streamOnline(srv, "fast") })
	fast := time.Since(start)
	if !streamOnline(srv, "slow") {
		t.Error("修改配置后旧流未沿用原周期")
	}
	shellWaitFor(t, "长周期结束", func() bool { return !streamOnline(srv, "slow") })
	slow := time.Since(start)
	t.Logf("快 %v 慢 %v", fast, slow)
	if slow < 900*time.Millisecond || fast > 800*time.Millisecond {
		t.Error("读样周期不符")
	}
}

// TestMP4FragmentEOF 从实际接收端读到自然结束，防止循环播放掩盖首段音视频丢失。
func TestMP4FragmentEOF(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{})
	installSequence(t, srv)
	for _, tc := range []struct {
		path string
		ms   int
	}{{"seq/initial.mp4", 533}, {"seq/frag.mp4", 1002}} {
		t.Run(tc.path, func(t *testing.T) {
			m := sequenceAPI(t, srv, "loadMP4File", "file_path", tc.path, "file_repeat", "0", "enable_hls", "0")
			t.Log(m)
			if m["code"] != float64(0) || m["data"].(map[string]any)["duration_ms"] != float64(tc.ms) {
				t.Fatal(m)
			}
			b, err := liveSample(t.Context(), srv, "http", "flv", func(r io.Reader) ([]byte, error) {
				return io.ReadAll(io.LimitReader(r, flvSampleLimit))
			})
			if err != nil {
				t.Fatal(err)
			}
			shellWaitFor(t, "自然注销", func() bool { return !streamOnline(srv, "flv41") })
			// 固定镜像三次首次接入空头分片时都从 21 毫秒开始，Go 保留与源文件一致的 0 毫秒 AAC 包。
			first := 0
			if srv.Target() == harness.TargetOracle && tc.path == "seq/frag.mp4" {
				first = 1
			}
			checkFragmentPackets(t, b, first)
			if got := sequenceColors(t, b); got != "RRRRRRRRRR" {
				t.Errorf("期望十帧连续的红色画面，实际 %s", got)
			}
		})
	}
}

// checkFragmentPackets 比较整段音视频时间戳和解码后的音频长度，不能只凭轨道信息判断首段是否完整。
func checkFragmentPackets(t *testing.T, b []byte, first int) {
	var video, audio []uint32
	if err := flv.ParseStream(bytes.NewReader(b), func(p *rtmp.Packet) error {
		if !p.IsConfigFrame() {
			switch p.Type {
			case rtmp.TypeVideo:
				video = append(video, p.Timestamp)
			case rtmp.TypeAudio:
				audio = append(audio, p.Timestamp)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-xerror", "-i", "pipe:0", "-map", "0:a:0", "-f", "s16le", "pipe:1")
	cmd.Stdin = bytes.NewReader(b)
	pcm, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("视频 DTS %v，音频 DTS %v，PCM %d", video, audio, len(pcm)/2)
	if len(video) != 10 {
		t.Errorf("视频 %d 帧", len(video))
	} else {
		sequenceTimes(t, video, true)
	}
	if len(audio) != 48-first || len(pcm) != (48-first)*1024*2 || len(bytes.Trim(pcm, "\x00")) == 0 {
		t.Errorf("音频 %d 包，解码 %d 样点", len(audio), len(pcm)/2)
	}
	for i, stamp := range audio {
		if stamp != uint32((i+first)*1024/48) {
			t.Errorf("音频第 %d 包 DTS %d", i, stamp)
			break
		}
	}
}
