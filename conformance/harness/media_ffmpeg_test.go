package harness

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ffmpegTestTimeout 是单次生成、探测的最长时间，只在机器极慢时才会用到。
const ffmpegTestTimeout = 60 * time.Second

// requireEncoders 在本机的 ffmpeg 没有编进某个编码器时跳过测试（有的发行版精简构建不带 libx265）。
func requireEncoders(t *testing.T, names ...string) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "ffmpeg", "-hide_banner", "-encoders").Output()
	if err != nil {
		t.Fatalf("列出 ffmpeg 编码器: %v", err)
	}
	for _, name := range names {
		if !strings.Contains(string(out), " "+name+" ") {
			t.Skipf("本机 ffmpeg 没有编码器 %s", name)
		}
	}
}

// probeFile 探测本地文件的流信息，失败就终止测试。
func probeFile(t *testing.T, path string) []ProbeStream {
	t.Helper()
	streams, err := Probe(t.Context(), path, ffmpegTestTimeout)
	if err != nil {
		t.Fatalf("探测 %s: %v", path, err)
	}
	return streams
}

// wantStreams 逐项核对探测结果：期望值里为零值的字段表示“不关心”（比如 wav 里的音频编码标签没有可读文字），
// 其余字段必须完全相等；流的个数和顺序也必须一致。
func wantStreams(t *testing.T, got, want []ProbeStream) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("流的个数 %d，期望 %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if w.CodecTag == "" {
			g.CodecTag = ""
		}
		if g != w {
			t.Fatalf("第 %d 条流 %+v，期望 %+v", i, got[i], w)
		}
	}
}

// TestGenerateFile_probe 生成的文件用 ffprobe 读回来：编码、标签、像素格式、画面、采样率、声道逐项核对。
func TestGenerateFile_probe(t *testing.T) {
	RequireFFmpeg(t)
	requireEncoders(t, "libx264", "libx265")
	video264 := ProbeStream{CodecType: "video", CodecName: "h264", CodecTag: "avc1", PixFmt: "yuv420p", Width: 320, Height: 240}
	videoHEVC := ProbeStream{CodecType: "video", CodecName: "hevc", CodecTag: "hvc1", PixFmt: "yuv420p", Width: 320, Height: 240}
	audioAAC := ProbeStream{CodecType: "audio", CodecName: "aac", CodecTag: "mp4a", SampleRate: 44100, Channels: 1}
	cases := []struct {
		name, file string
		spec       StreamSpec
		want       []ProbeStream
	}{
		{"h264加aac", "a.mp4", StreamSpec{Video: "h264", Audio: "aac", Duration: time.Second}, []ProbeStream{video264, audioAAC}},
		{"h265加aac带hvc1标签", "b.mp4", StreamSpec{Video: "h265", Audio: "aac", Duration: time.Second}, []ProbeStream{videoHEVC, audioAAC}},
		{
			"自定义画面", "c.mp4",
			StreamSpec{Video: "h264", Duration: time.Second, Width: 640, Height: 360, FPS: 25},
			[]ProbeStream{{CodecType: "video", CodecName: "h264", CodecTag: "avc1", PixFmt: "yuv420p", Width: 640, Height: 360}},
		},
		{
			"g711a的wav", "d.wav",
			StreamSpec{Audio: "g711a", Duration: time.Second},
			[]ProbeStream{{CodecType: "audio", CodecName: "pcm_alaw", SampleRate: 8000, Channels: 1}},
		},
		{
			"g711u的wav自定义采样率", "e.wav",
			StreamSpec{Audio: "g711u", Duration: time.Second, SampleRate: 16000},
			[]ProbeStream{{CodecType: "audio", CodecName: "pcm_mulaw", SampleRate: 16000, Channels: 1}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), tc.file)
			if err := GenerateFile(t.Context(), path, tc.spec); err != nil {
				t.Fatal(err)
			}
			wantStreams(t, probeFile(t, path), tc.want)
		})
	}
}

// TestGenerateFile_rejectsBadSpec 规格不合法时直接报错，不会去启动 ffmpeg 生成一个残缺文件。
func TestGenerateFile_rejectsBadSpec(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.mp4")
	if err := GenerateFile(t.Context(), path, StreamSpec{Video: "h264", Width: 321}); err == nil {
		t.Fatalf("奇数宽度应当报错")
	}
	if _, err := Probe(t.Context(), path, time.Second); err == nil {
		t.Fatalf("文件不应被生成")
	}
}

// keyframeTimes 用 ffprobe 列出视频流所有关键帧的时间点（秒）。
func keyframeTimes(t *testing.T, path string) []float64 {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-select_streams", "v:0", "-skip_frame", "nokey",
		"-show_entries", "frame=pts_time", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("列关键帧: %v", err)
	}
	var times []float64
	for line := range strings.FieldsSeq(string(out)) {
		v, err := strconv.ParseFloat(strings.TrimSuffix(line, ","), 64)
		if err != nil {
			t.Fatalf("关键帧时间 %q: %v", line, err)
		}
		times = append(times, v)
	}
	return times
}

// TestGenerateFile_keyframeEverySecond 生成的 H.264 和 H.265 都是每秒一个关键帧：
// 默认的 250 帧一个关键帧会让播放器等十几秒才出首帧。
func TestGenerateFile_keyframeEverySecond(t *testing.T) {
	RequireFFmpeg(t)
	requireEncoders(t, "libx264", "libx265")
	for _, video := range []string{"h264", "h265"} {
		t.Run(video, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "k.mp4")
			if err := GenerateFile(t.Context(), path, StreamSpec{Video: video, Duration: 4 * time.Second, FPS: 10}); err != nil {
				t.Fatal(err)
			}
			times := keyframeTimes(t, path)
			if len(times) < 4 {
				t.Fatalf("4 秒的视频至少应有 4 个关键帧，实际 %v", times)
			}
			for i := 1; i < len(times); i++ {
				if gap := times[i] - times[i-1]; gap > 1.05 {
					t.Fatalf("关键帧间隔 %.3f 秒超过 1 秒: %v", gap, times)
				}
			}
		})
	}
}

// TestBuildPushArgs_encodesLikeGenerate 推流用的参数写进本地 flv 文件，读回来的编码和生成文件一致：
// 证明推流和生成文件共用同一份编码设置，而不仅仅是参数文字相同。
func TestBuildPushArgs_encodesLikeGenerate(t *testing.T) {
	RequireFFmpeg(t)
	requireEncoders(t, "libx264")
	path := filepath.Join(t.TempDir(), "push.flv")
	args, err := buildPushArgs([]string{"-f", "flv"}, path, StreamSpec{Video: "h264", Audio: "aac", Duration: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	args = append([]string{"-y"}, args...)
	if err := runFFmpegCtx(t.Context(), args...); err != nil {
		t.Fatal(err)
	}
	wantStreams(t, probeFile(t, path), []ProbeStream{
		{CodecType: "video", CodecName: "h264", PixFmt: "yuv420p", Width: 320, Height: 240},
		{CodecType: "audio", CodecName: "aac", SampleRate: 44100, Channels: 1},
	})
}

// TestPush_connectionRefused 推流目标端口没人监听时，ffmpeg 自己失败退出：
// Wait 返回退出错误，日志里有拒绝连接的原因，Stop 不吞掉这个错误。
func TestPush_connectionRefused(t *testing.T) {
	RequireFFmpeg(t)
	spec := StreamSpec{Video: "h264", Duration: time.Second}
	closed := closedLocalPort(t)
	pushers := map[string]func(context.Context) (*Pusher, error){
		"rtmp": func(ctx context.Context) (*Pusher, error) { return PushRTMP(ctx, "rtmp://"+closed+"/live/x", spec) },
		"rtsp": func(ctx context.Context) (*Pusher, error) {
			return PushRTSP(ctx, "rtsp://"+closed+"/live/x", spec, "tcp")
		},
	}
	for name, start := range pushers {
		t.Run(name, func(t *testing.T) {
			p, err := start(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			waitErr := p.Wait()
			if _, ok := errors.AsType[*exec.ExitError](waitErr); !ok {
				t.Fatalf("Wait=%v，期望 ffmpeg 的退出错误\n日志: %s", waitErr, p.Logs())
			}
			if !strings.Contains(p.Logs(), closed) {
				t.Fatalf("日志里应有连接失败的目标地址 %s: %s", closed, p.Logs())
			}
			if runtime.GOOS != "windows" && !strings.Contains(p.Logs(), "refused") {
				t.Fatalf("日志里应有拒绝连接的原因: %s", p.Logs())
			}
			if got := p.Stop(); got != waitErr {
				t.Fatalf("Stop=%v，期望和 Wait 相同的 %v", got, waitErr)
			}
		})
	}
}

// closedLocalPort 返回一个刚刚确认空闲、现在没有任何程序监听的本机地址（host:port），用来制造“连接被拒绝”。
func closedLocalPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// TestProbe_failureCarriesStderr 探测失败时错误里带着 ffprobe 写在标准错误里的原因，方便定位。
func TestProbe_failureCarriesStderr(t *testing.T) {
	RequireFFmpeg(t)
	missing := filepath.Join(t.TempDir(), "missing.mp4")
	_, err := Probe(t.Context(), missing, ffmpegTestTimeout)
	if err == nil || !strings.Contains(err.Error(), "No such file or directory") {
		t.Fatalf("探测不存在的文件应返回带 ffprobe 错误文字的错误，实际 %v", err)
	}
}

// TestProbe_timeoutCarriesCause 对端一直不回应时，Probe 在超时后返回，错误里写明是超时。
func TestProbe_timeoutCarriesCause(t *testing.T) {
	RequireFFmpeg(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ln.Close() // 尽力清理：测试结束时关闭只接受连接不回应的监听
	})
	_, err = Probe(t.Context(), "http://"+ln.Addr().String()+"/x.mp4", 300*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("期望超时错误，实际 %v", err)
	}
}
