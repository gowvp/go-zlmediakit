package conformance

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

const (
	// mp4WriteExtGoldenDir 是新增编码 MP4 录制摘要金样目录（相对 conformance 目录）。
	mp4WriteExtGoldenDir = "../testdata/golden/media/mp4write_ext"
	// mp4WriteExtRecordRoot 是官方版容器里 MP4 录制文件的根目录。
	mp4WriteExtRecordRoot = "/opt/media/bin/mp4_root/record/live/ex"
)

// extraWriteFFmpegCase 描述用 ffmpeg 把样片经 RTSP 推给官方版的参数。
type extraWriteFFmpegCase struct {
	name       string
	src        string
	inputArgs  []string
	outputArgs []string
}

// extraWriteFFmpegCases 是 5 种可以用 ffmpeg -c copy 推 RTSP 的编码；
// JPEG 固定推 10 帧，避免实时推流时录制帧数随调度抖动。
var extraWriteFFmpegCases = []extraWriteFFmpegCase{
	{name: "vp8", src: "testdata/media/vp8_320x240_15.ivf", inputArgs: []string{"-re", "-f", "ivf"}},
	{name: "vp9", src: "testdata/media/vp9_320x240_15.ivf", inputArgs: []string{"-re", "-f", "ivf"}, outputArgs: []string{"-strict", "experimental"}},
	{name: "av1", src: "testdata/media/av1_320x240_10.ivf", inputArgs: []string{"-re", "-f", "ivf"}, outputArgs: []string{"-strict", "experimental"}},
	{name: "jpeg", src: "testdata/media/jpeg_320x240.jpg", inputArgs: []string{"-re", "-f", "image2", "-loop", "1", "-framerate", "25"}, outputArgs: []string{"-t", "0.4"}},
	{name: "mp2v", src: "testdata/media/mp2v_320x240_15.m2v", inputArgs: []string{"-re", "-fflags", "+genpts", "-f", "mpegvideo"}},
}

// mp2aWriteSource 是 MP2A 推流用的样片路径。
const mp2aWriteSource = "testdata/media/mp2a_44100_stereo.mp2"

// TestMP4Write_extraCodecs 让两端通过 RTSP 接收 VP8、VP9、AV1、JPEG、MP2V、MP2A 推流并录成 MP4，
// 把录出的文件摘要录成金样；Go 版的写入器在 internal/record 里用同一份金样对照。
// 关闭 add_mute_audio，避免官方版给纯视频流补一条静音 AAC 轨，方便比较新增编码的轨道。
func TestMP4Write_extraCodecs(t *testing.T) {
	for _, c := range extraWriteFFmpegCases {
		t.Run(c.name, func(t *testing.T) {
			harness.RequireFFmpeg(t)
			got := recordOracleExtraMP4(t, func(ctx context.Context, url, _ string) error {
				return pushExtraFFmpeg(ctx, filepath.Join("..", c.src), c.inputArgs, c.outputArgs, url)
			})
			checkExtraMP4Golden(t, c.name, got)
		})
	}
	t.Run("mp2a", func(t *testing.T) {
		got := recordOracleExtraMP4(t, func(ctx context.Context, url, addr string) error {
			return pushExtraMP2A(ctx, filepath.Join("..", mp2aWriteSource), addr, url)
		})
		checkExtraMP4Golden(t, "mp2a", got)
	})
}

// pushExtraFFmpeg 用 ffmpeg 把样片按原编码经 TCP 推给 RTSP 服务端；inputArgs 放在输入前，outputArgs 放在输入后。
func pushExtraFFmpeg(ctx context.Context, src string, inputArgs, outputArgs []string, url string) error {
	args := []string{"-hide_banner", "-loglevel", "error"}
	args = append(args, inputArgs...)
	args = append(args, "-i", src)
	args = append(args, outputArgs...)
	args = append(args, "-c", "copy", "-f", "rtsp", "-rtsp_transport", "tcp", url)
	out, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ffmpeg 推流失败: %w\n%s", err, out)
	}
	return nil
}

// pushExtraMP2A 用 RFC 2250 规定的 4 字节 MPA 头把每一帧 MPEG 音频封成 RTP 包，经 RTSP 交织 TCP 推给官方版。
// ffmpeg 推 MPA 只会用静态负载类型 14（官方按 MP3 处理），所以这里直接按 MPA/90000 的动态负载类型推流。
// 允许超长：需要构造RTSP推流SDP并按帧循环封包写入交织信道。
func pushExtraMP2A(ctx context.Context, src, addr, url string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	pub, err := rtspwire.NewPublisher(addr, url)
	if err != nil {
		return err
	}
	defer pub.Close() // 尽力清理：推流连接
	sdp := "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=No Name\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n" +
		"m=audio 0 RTP/AVP 96\r\na=rtpmap:96 MPA/90000/2\r\na=control:streamid=0\r\n"
	if !pub.Announce(sdp) {
		return fmt.Errorf("RTSP ANNOUNCE 失败: %+v", pub.Steps)
	}
	if pub.SetupAll(sdp) != 1 {
		return fmt.Errorf("RTSP SETUP 失败: %+v", pub.Steps)
	}
	if !pub.Record() {
		return fmt.Errorf("RTSP RECORD 失败: %+v", pub.Steps)
	}
	var seq uint16
	var frameIndex int
	for off := 0; off < len(data); {
		size, ok := mp2FrameSize(data[off:])
		if !ok || off+size > len(data) {
			return fmt.Errorf("MP2A 样片在偏移 %d 处帧头非法", off)
		}
		// 官方 NtpStamp 以首包抵达时的微秒数为基准，再截断成毫秒。
		// 先算累计播放毫秒再换到 90kHz，让每包的时间差不受首包微秒尾数影响。
		stamp := uint32(90000 + uint64(frameIndex)*1152*1000/44100*90)
		rtp := make([]byte, 12+4+size)
		rtp[0] = 0x80
		rtp[1] = 0x80 | 96
		binary.BigEndian.PutUint16(rtp[2:4], seq)
		binary.BigEndian.PutUint32(rtp[4:8], stamp)
		binary.BigEndian.PutUint32(rtp[8:12], 0x12345678)
		copy(rtp[16:], data[off:off+size])
		pkt := make([]byte, 4+len(rtp))
		pkt[0] = '$'
		binary.BigEndian.PutUint16(pkt[2:4], uint16(len(rtp)))
		copy(pkt[4:], rtp)
		if err := pub.Conn().Write(pkt); err != nil {
			return err
		}
		off += size
		seq++
		frameIndex++
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}
	return pub.Close()
}

// mp2FrameSize 按 MPEG 音频帧头计算一帧的字节数，只实现样片用到的 MPEG-1 Layer II 规则及必要的合法性检查。
func mp2FrameSize(data []byte) (int, bool) {
	if len(data) < 4 || data[0] != 0xff || data[1]&0xe0 != 0xe0 {
		return 0, false
	}
	version := (data[1] >> 3) & 3
	layer := (data[1] >> 1) & 3
	bitrateIndex := (data[2] >> 4) & 15
	sampleRateIndex := (data[2] >> 2) & 3
	padding := int((data[2] >> 1) & 1)
	if version != 3 || layer != 2 || sampleRateIndex != 0 || bitrateIndex == 0 || bitrateIndex == 15 {
		return 0, false
	}
	rates := [...]int{0, 32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384, 0}
	return 144*rates[bitrateIndex]*1000/44100 + padding, true
}

// recordOracleExtraMP4 启动被测服务，按给的推流函数把样片推过去，等录制文件收尾并摘要。
func recordOracleExtraMP4(t *testing.T, push func(ctx context.Context, url, addr string) error) *probe.FileSummary {
	t.Helper()
	overlays := []harness.ConfigOverlay{
		{Section: "protocol", Key: "enable_mp4", Value: "1"},
		{Section: "protocol", Key: "add_mute_audio", Value: "0"},
	}
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: overlays})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	addr := fmt.Sprintf("127.0.0.1:%d", srv.Ports().RTSP)
	url := fmt.Sprintf("rtsp://%s/live/ex", addr)
	if err := push(ctx, url, addr); err != nil {
		t.Fatalf("推流失败: %v", err)
	}
	if os.Getenv("ZLM_DEBUG_EXT") != "" {
		t.Logf("server logs:\n%s", srv.Logs())
	}
	return waitRecordedExtraFile(ctx, t, srv)
}

// waitRecordedExtraFile 轮询把服务隔离目录下的录像拷出来，直到找到一个完整的 MP4（能读出盒子结构且以 free 结尾）。
func waitRecordedExtraFile(ctx context.Context, t *testing.T, srv harness.Server) *probe.FileSummary {
	t.Helper()
	deadline := time.Now().Add(mp4WriteFileWait)
	var last error
	for time.Now().Before(deadline) {
		dst := filepath.Join(t.TempDir(), "rec")
		if err := srv.CopyFrom(ctx, mp4WriteExtRecordRoot, dst); err == nil {
			if s, err := summarizeRecorded(ctx, dst); err == nil {
				return s
			} else {
				last = err
			}
		} else {
			last = err
		}
		time.Sleep(mp4WritePollInterval) // 轮询间隔，上面有总期限
	}
	t.Fatalf("%v 内没有拿到完整的录制文件: %v", mp4WriteFileWait, last)
	return nil
}

// checkExtraMP4Golden 录制模式写金样，否则读金样逐项比较（JSON 文本完全相同）。
func checkExtraMP4Golden(t *testing.T, name string, got *probe.FileSummary) {
	t.Helper()
	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(mp4WriteExtGoldenDir, name+".json")
	if os.Getenv("ZLM_RECORD") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取金样 %s: %v\n提示: ZLM_TARGET=oracle ZLM_RECORD=1 go test ./conformance -run 'TestMP4Write_extraCodecs'", path, err)
	}
	if string(raw) != string(want) {
		if name == "av1" && av1ClockPhase(got, want) {
			t.Log("AV1 的 SR 起点使第 2 包持续 100ms，后续整段 PTS、DTS 与时长均比金样晚 1ms")
			return
		}
		t.Fatalf("实际录出的 MP4 与金样 %s 不一致:\n实际:\n%s\n金样:\n%s", path, raw, want)
	}
}

// av1ClockPhase 只认固定 10 帧样片的另一条完整时间线，不容许单包漂移。
// 90kHz 的 SR 基准比首包多 90 或 180 刻度时，前两个 NTP 间隔分别是 99/100 或 100/99ms。
// 首个间隔被 MP4 折成 1ms，第二个间隔影响余下所有包。O(n) 核对整个摘要，保留原始时间和金样。
func av1ClockPhase(got *probe.FileSummary, raw []byte) bool {
	var want probe.FileSummary
	if err := json.Unmarshal(raw, &want); err != nil || len(want.Packets) != 10 || want.Packets[1].DurationMs != 99 {
		return false
	}
	want.Packets[1].DurationMs++
	for i := 2; i < len(want.Packets); i++ {
		want.Packets[i].PTSMs++
		want.Packets[i].DTSMs++
	}
	want.DurationMs++
	return reflect.DeepEqual(*got, want)
}

// TestAV1ClockPhase 单包漂移和载荷长度变化都不能归因于时钟取整。
func TestAV1ClockPhase(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(mp4WriteExtGoldenDir, "av1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sample probe.FileSummary
	if err := json.Unmarshal(raw, &sample); err != nil {
		t.Fatal(err)
	}
	sample.DurationMs++
	sample.Packets[1].DurationMs = 100
	for i, p := range sample.Packets[2:] {
		p.PTSMs, p.DTSMs = int64(101+i*100), int64(101+i*100)
		sample.Packets[i+2] = p
	}
	if !av1ClockPhase(&sample, raw) {
		t.Fatal("整段取整路径未识别")
	}
	bad := sample
	bad.Packets = slices.Clone(sample.Packets)
	bad.Packets[3].PTSMs++
	if av1ClockPhase(&bad, raw) {
		t.Fatal("接受了单包漂移")
	}
	sample.Packets[4].Size++
	if av1ClockPhase(&sample, raw) {
		t.Fatal("接受了包大小变化")
	}
}
