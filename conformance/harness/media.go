package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// defaultVideoWidth、defaultVideoHeight、defaultVideoFPS 是 StreamSpec 没有指定画面时用的默认值。
	defaultVideoWidth  = 320
	defaultVideoHeight = 240
	defaultVideoFPS    = 15

	// defaultAACSampleRate 和 defaultG711SampleRate 是 StreamSpec 没有指定采样率时按音频编码选的默认值；
	// G.711 在 RTSP、RTMP 里都只用 8000Hz。
	defaultAACSampleRate  = 44100
	defaultG711SampleRate = 8000

	// sineFrequencyHz 是音频测试信号的频率。
	sineFrequencyHz = 1000

	// defaultGenerateSeconds 是生成文件时没有指定时长的默认秒数。
	defaultGenerateSeconds = "3600"

	// pusherStopGrace 是 Stop 发出中断信号之后，等推流进程自己退出的最长时间，超过就强杀。
	pusherStopGrace = 2 * time.Second
)

// 支持的编码简写，同时也是 StreamSpec.Video、StreamSpec.Audio 允许的取值。
const (
	videoH264  = "h264"
	videoH265  = "h265"
	audioAAC   = "aac"
	audioG711A = "g711a"
	audioG711U = "g711u"
)

// StreamSpec 描述 lavfi 生成的测试流参数。Video 为 h264、h265 或空，Audio 为 aac、g711a、g711u 或空，
// 两者不能同时为空；画面和采样率为 0 时用默认值。
type StreamSpec struct {
	Video              string
	Audio              string
	Duration           time.Duration
	Width, Height, FPS int
	SampleRate         int
}

// lockedBuffer 是带锁的字节缓冲：ffmpeg 的输出拷贝协程在写，测试在读，两边不能同时碰同一块内存。
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write 追加一段输出。
func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String 返回目前为止收到的全部输出。
func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Pusher 表示一条 ffmpeg 推流子进程。进程的 Wait 只在启动时由一个协程调用一次，
// 结果存起来，Stop 和 Wait 都等这个结果，所以它们可以重复调用、并发调用。
type Pusher struct {
	cmd      *exec.Cmd
	logs     lockedBuffer
	done     chan struct{}
	waitErr  error
	grace    time.Duration
	stopOnce sync.Once
	stopErr  error
}

// ProbeStream 是 ffprobe 解析出的一条流信息。
type ProbeStream struct {
	CodecType, CodecName string
	CodecTag             string
	PixFmt               string
	Width, Height        int
	SampleRate, Channels int
}

// RequireFFmpeg 在缺少 ffmpeg 或 ffprobe 时跳过测试。
func RequireFFmpeg(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("未找到 ffmpeg: " + err.Error())
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("未找到 ffprobe: " + err.Error())
	}
}

// GenerateFile 用 lavfi 生成指定编码的本地媒体文件。
func GenerateFile(ctx context.Context, path string, spec StreamSpec) error {
	args, err := buildGenerateArgs(path, spec)
	if err != nil {
		return err
	}
	return runFFmpegCtx(ctx, args...)
}

// PushRTMP 以 -re 推送测试流到 RTMP URL，编码参数和 GenerateFile 完全一致。
func PushRTMP(ctx context.Context, raw string, spec StreamSpec) (*Pusher, error) {
	opts := []string{"-f", "flv"}
	// 测试台给回环地址用自签证书，只对本机 RTMPS 测试关闭证书校验。
	if u, err := url.Parse(raw); err == nil && u.Scheme == "rtmps" && u.Hostname() == "127.0.0.1" {
		opts = append(opts, "-tls_verify", "0")
	}
	args, err := buildPushArgs(opts, raw, spec)
	if err != nil {
		return nil, err
	}
	return startPusher(ctx, "ffmpeg", args...)
}

// PushRTSP 推送测试流到 RTSP URL，transport 为 tcp 或 udp，编码参数和 GenerateFile 完全一致。
func PushRTSP(ctx context.Context, url string, spec StreamSpec, transport string) (*Pusher, error) {
	if transport != "tcp" && transport != "udp" {
		return nil, fmt.Errorf("RTSP 传输方式只能是 tcp 或 udp，实际是 %q", transport)
	}
	args, err := buildPushArgs([]string{"-f", "rtsp", "-rtsp_transport", transport}, url, spec)
	if err != nil {
		return nil, err
	}
	return startPusher(ctx, "ffmpeg", args...)
}

// Stop 让推流进程结束并等到它真的退出：先发中断信号，宽限时间内没有退出就强杀（Windows 不支持中断信号，直接强杀）。
// 进程是被 Stop 结束的，返回 nil；如果进程在 Stop 之前就已经自己结束了（比如连接被拒绝），返回它自己的退出错误。
// Stop 可以重复调用、并发调用，结果相同。
func (p *Pusher) Stop() error {
	if p == nil {
		return nil
	}
	p.stopOnce.Do(func() { p.stopErr = p.terminate() })
	return p.stopErr
}

// terminate 是 Stop 的实际工作：只会被 stopOnce 执行一次。
func (p *Pusher) terminate() error {
	select {
	case <-p.done:
		return p.waitErr
	default:
	}
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		if kill := p.cmd.Process.Kill(); kill != nil && !errors.Is(kill, os.ErrProcessDone) {
			return fmt.Errorf("结束推流进程: %w", errors.Join(err, kill))
		}
	}
	timer := time.NewTimer(p.grace)
	defer timer.Stop()
	select {
	case <-p.done:
	case <-timer.C:
		if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return fmt.Errorf("强杀推流进程: %w", err)
		}
		<-p.done
	}
	return nil
}

// Wait 等待推流进程结束，返回进程的退出结果；可以重复调用。
func (p *Pusher) Wait() error {
	if p == nil {
		return nil
	}
	<-p.done
	return p.waitErr
}

// Logs 返回 ffmpeg 合并输出，便于测试失败时诊断。
func (p *Pusher) Logs() string {
	if p == nil {
		return ""
	}
	return p.logs.String()
}

// Probe 调用 ffprobe 列出 URL 下的流信息。标准输出只放 JSON，错误信息在标准错误里，
// 两者分开收集：失败时错误里带着 ffprobe 的错误文字，超时时错误里带着超时原因。
func Probe(ctx context.Context, url string, timeout time.Duration) ([]ProbeStream, error) {
	path, err := exec.LookPath("ffprobe")
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(cctx, path, "-v", "error", "-print_format", "json", "-show_streams", url)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffprobe %s: %w: %s", url, errors.Join(err, cctx.Err()), strings.TrimSpace(stderr.String()))
	}
	return parseProbeJSON(stdout.Bytes())
}

// normalizeSpec 校验 StreamSpec 并补上默认值：编码简写必须是支持的，视频和音频不能都没有，
// 数值不能为负，画面宽高必须是偶数（yuv420p 的要求）。返回补好默认值的副本。
func normalizeSpec(spec StreamSpec) (StreamSpec, error) {
	if spec.Video == "" && spec.Audio == "" {
		return spec, errors.New("StreamSpec 的 Video 和 Audio 不能同时为空")
	}
	if spec.Video != "" && spec.Video != videoH264 && spec.Video != videoH265 {
		return spec, fmt.Errorf("不支持的视频编码 %q，只支持 %s、%s", spec.Video, videoH264, videoH265)
	}
	if !slices.Contains([]string{"", audioAAC, audioG711A, audioG711U}, spec.Audio) {
		return spec, fmt.Errorf("不支持的音频编码 %q，只支持 %s、%s、%s", spec.Audio, audioAAC, audioG711A, audioG711U)
	}
	if min(spec.Width, spec.Height, spec.FPS, spec.SampleRate) < 0 || spec.Duration < 0 {
		return spec, fmt.Errorf("StreamSpec 的宽、高、帧率、采样率、时长都不能为负: %+v", spec)
	}
	if spec.Width%2 != 0 || spec.Height%2 != 0 {
		return spec, fmt.Errorf("画面宽高必须是偶数，实际是 %dx%d", spec.Width, spec.Height)
	}
	spec.Width = defaultIfZero(spec.Width, defaultVideoWidth)
	spec.Height = defaultIfZero(spec.Height, defaultVideoHeight)
	spec.FPS = defaultIfZero(spec.FPS, defaultVideoFPS)
	spec.SampleRate = defaultIfZero(spec.SampleRate, defaultSampleRate(spec.Audio))
	return spec, nil
}

// defaultIfZero 在 v 为 0 时返回默认值 def。
func defaultIfZero(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

// buildGenerateArgs 组装 ffmpeg 生成本地文件的参数列表：输入、时长、编码参数、输出路径。
// 扩展名是 wav 时只输出音频；mp4、mov、m4v 里的 H.265 要打上 hvc1 标签，苹果系的播放器才认。
func buildGenerateArgs(path string, spec StreamSpec) ([]string, error) {
	spec, err := normalizeSpec(spec)
	if err != nil {
		return nil, err
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	args := slices.Concat([]string{"-y"}, buildLavfiInputArgs(spec), []string{"-t", durationSec(spec)})
	if ext == "wav" {
		if spec.Audio == "" {
			return nil, errors.New("输出 wav 需要 Audio")
		}
		return append(args, "-vn", "-c:a", audioCodec(spec.Audio), "-ar", strconv.Itoa(spec.SampleRate), "-ac", "1", path), nil
	}
	hvc1 := slices.Contains([]string{"mp4", "mov", "m4v"}, ext)
	return append(slices.Concat(args, buildEncodeArgs(spec, hvc1)), path), nil
}

// buildPushArgs 组装 ffmpeg 推流的参数列表：-re 按实时速度读、输入、时长（指定了才限制）、
// 和生成文件完全相同的编码参数、封装参数和目标地址。
func buildPushArgs(muxer []string, url string, spec StreamSpec) ([]string, error) {
	spec, err := normalizeSpec(spec)
	if err != nil {
		return nil, err
	}
	args := slices.Concat([]string{"-re"}, buildLavfiInputArgs(spec))
	if spec.Duration > 0 {
		args = append(args, "-t", durationSec(spec))
	}
	return append(slices.Concat(args, buildEncodeArgs(spec, false), muxer), url), nil
}

// buildEncodeArgs 返回输出侧的编码参数，生成文件和推流共用，保证两者产出同样的码流。
// 视频：yuv420p（lavfi 的画面是 rgb24，libx264 默认会选 yuv444p，ZLMediaKit 和大多数播放器解不了）、
// 每秒一个关键帧、不用 B 帧、最快预设；没有这些，默认 250 帧才一个关键帧，等首帧要十几秒。
// 音频：显式指定采样率和单声道，lavfi 的 sine 本来就是单声道。
func buildEncodeArgs(spec StreamSpec, hvc1 bool) []string {
	var args []string
	fps := strconv.Itoa(spec.FPS)
	switch spec.Video {
	case videoH264:
		args = append(args, "-c:v", "libx264", "-pix_fmt", "yuv420p", "-preset", "ultrafast", "-tune", "zerolatency", "-g", fps, "-bf", "0")
	case videoH265:
		args = append(args, "-c:v", "libx265", "-pix_fmt", "yuv420p", "-preset", "ultrafast",
			"-x265-params", "keyint="+fps+":min-keyint="+fps+":bframes=0:repeat-headers=1")
		if hvc1 {
			args = append(args, "-tag:v", "hvc1")
		}
	}
	if spec.Audio != "" {
		args = append(args, "-c:a", audioCodec(spec.Audio), "-ar", strconv.Itoa(spec.SampleRate), "-ac", "1")
	}
	return args
}

// buildLavfiInputArgs 用 lavfi 构造音视频输入源参数；spec 必须已经过 normalizeSpec。
func buildLavfiInputArgs(spec StreamSpec) []string {
	var args []string
	if spec.Video != "" {
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("testsrc=size=%dx%d:rate=%d", spec.Width, spec.Height, spec.FPS))
	}
	if spec.Audio != "" {
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=%d:sample_rate=%d", sineFrequencyHz, spec.SampleRate))
	}
	return args
}

// durationSec 把时长转成 ffmpeg -t 接受的秒数字符串。
func durationSec(spec StreamSpec) string {
	if spec.Duration <= 0 {
		return defaultGenerateSeconds
	}
	return fmt.Sprintf("%.3f", spec.Duration.Seconds())
}

// defaultSampleRate 按音频编码选择默认采样率。
func defaultSampleRate(audio string) int {
	if strings.HasPrefix(audio, "g711") {
		return defaultG711SampleRate
	}
	return defaultAACSampleRate
}

// audioCodec 把规格里的 audio 简写映射到 ffmpeg 编码器名；spec 已经过 normalizeSpec，不会有别的取值。
func audioCodec(a string) string {
	switch a {
	case audioG711A:
		return "pcm_alaw"
	case audioG711U:
		return "pcm_mulaw"
	default:
		return "aac"
	}
}

// runFFmpegCtx 运行一次 ffmpeg 并在失败时附带合并输出。
func runFFmpegCtx(ctx context.Context, args ...string) error {
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

// startPusher 启动后台进程（推流时是 ffmpeg）并收集日志；进程的 Wait 由唯一的协程完成。
func startPusher(ctx context.Context, bin string, args ...string) (*Pusher, error) {
	path, err := exec.LookPath(bin)
	if err != nil {
		return nil, err
	}
	p := &Pusher{done: make(chan struct{}), grace: pusherStopGrace}
	p.cmd = exec.CommandContext(ctx, path, args...)
	p.cmd.Stdout = &p.logs
	p.cmd.Stderr = &p.logs
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		p.waitErr = p.cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

// parseSampleRate 解析 ffprobe 给的采样率：视频流没有这个字段（空串），按 0 处理；有但不是整数就报错。
func parseSampleRate(text string) (int, error) {
	if text == "" {
		return 0, nil
	}
	sr, err := strconv.Atoi(text)
	if err != nil {
		return 0, fmt.Errorf("ffprobe 的 sample_rate %q 不是整数: %w", text, err)
	}
	return sr, nil
}

// parseProbeJSON 从 ffprobe JSON 提取关心的流字段。
func parseProbeJSON(raw []byte) ([]ProbeStream, error) {
	var doc struct {
		Streams []struct {
			CodecType  string `json:"codec_type"`
			CodecName  string `json:"codec_name"`
			CodecTag   string `json:"codec_tag_string"`
			PixFmt     string `json:"pix_fmt"`
			Width      int    `json:"width"`
			Height     int    `json:"height"`
			SampleRate string `json:"sample_rate"`
			Channels   int    `json:"channels"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	out := make([]ProbeStream, 0, len(doc.Streams))
	for _, s := range doc.Streams {
		sr, err := parseSampleRate(s.SampleRate)
		if err != nil {
			return nil, err
		}
		out = append(out, ProbeStream{
			CodecType: s.CodecType, CodecName: s.CodecName, CodecTag: s.CodecTag, PixFmt: s.PixFmt,
			Width: s.Width, Height: s.Height, SampleRate: sr, Channels: s.Channels,
		})
	}
	return out, nil
}
