package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

const (
	// rtpCapGoldenDir 是 RTP 打包抓包金样目录（相对 conformance 目录）。
	rtpCapGoldenDir = "../testdata/golden/rtp/packetize"
	// rtpCapMediaDir 是样片目录（相对 conformance 目录）。
	rtpCapMediaDir = "../testdata/media"
	// rtpCapIdle 是拉流端连续这么久没收到包就认为这路流结束了。
	rtpCapIdle = 3 * time.Second
	// rtpCapDescribeRetry 是 DESCRIBE 拿不到流时的重试间隔。
	rtpCapDescribeRetry = 50 * time.Millisecond
	// rtpCapDescribeWait 是等推流端把流推出来的最长时间。
	rtpCapDescribeWait = 30 * time.Second
	// rtpCapPushTimeout 是整个用例（推流加抓包）的总期限。
	rtpCapPushTimeout = 3 * time.Minute
)

// rtpCapPacket 是抓到的一个 RTP 包：序号和时间戳都写成相对本轨第一个包的增量，
// 因为绝对起点是随机的（序号）或取决于推流端（时间戳）。
type rtpCapPacket struct {
	Marker  bool   `json:"marker"`
	PT      int    `json:"pt"`
	SeqDiff int    `json:"seq_diff"`
	TSDiff  int64  `json:"ts_diff"`
	Payload string `json:"payload"`
}

// rtpCapTrack 是一条轨道抓到的全部 RTP 包（RTCP 包不记）。
type rtpCapTrack struct {
	Control string `json:"control"`
	Codec   string `json:"codec"`
	// FirstTS 是保留下来的第一个包的绝对 RTP 时间戳（官方版按流内时间换算，和推流起点无关，可重复）。
	FirstTS uint32         `json:"first_ts"`
	Packets []rtpCapPacket `json:"packets"`

	clock int
	raw   []rtpCapRaw
}

// rtpCapRaw 是抓到的原始包：序号和时间戳是绝对值，归一化时才换成相对第一个保留包的增量。
type rtpCapRaw struct {
	seq     uint16
	ts      uint32
	marker  bool
	pt      int
	payload []byte
}

// rtpCapResult 是一个用例的金样：官方版给出的 SDP 和每条轨道的包序列。
type rtpCapResult struct {
	SDP    string        `json:"sdp"`
	Tracks []rtpCapTrack `json:"tracks"`
}

// rtpCapCase 描述一个抓包用例：样片、推流用的 ffmpeg 输入输出参数、要覆盖的配置。
type rtpCapCase struct {
	name string
	// input 是 ffmpeg 的 -i 之前的参数加样片文件名（样片相对 testdata/media）。
	input []string
	// codecArgs 是输出侧参数，例如 "-an", "-c", "copy"。
	codecArgs []string
	// config 是 [rtp] 等章节下要改的键值。
	config []harness.ConfigOverlay
}

// rtpCapCases 是全部抓包用例。
var rtpCapCases = []rtpCapCase{
	{name: "h264_small", input: []string{"-i", rtpCapMediaDir + "/h264_aac.mp4"}, codecArgs: rtpCapVideoCopy},
	{name: "h264_large", input: []string{"-framerate", "15", "-i", rtpCapMediaDir + "/h264_noisy_320x240_15.h264"}, codecArgs: rtpCapVideoCopy},
	{name: "h264_slices", input: []string{"-framerate", "15", "-i", rtpCapMediaDir + "/h264_slices_320x240_15.h264"}, codecArgs: rtpCapVideoCopy},
	{name: "h264_stap_a_off", input: []string{"-i", rtpCapMediaDir + "/h264_aac.mp4"}, codecArgs: rtpCapVideoCopy,
		config: rtpCapConf("rtp", "h264_stap_a", "0")},
	{name: "h264_mtu600", input: []string{"-framerate", "15", "-i", rtpCapMediaDir + "/h264_noisy_320x240_15.h264"}, codecArgs: rtpCapVideoCopy,
		config: rtpCapConf("rtp", "videoMtuSize", "600")},
	{name: "h264_low_latency", input: []string{"-framerate", "15", "-i", rtpCapMediaDir + "/h264_slices_320x240_15.h264"}, codecArgs: rtpCapVideoCopy,
		config: rtpCapConf("rtp", "lowLatency", "1")},
	{name: "h265_small", input: []string{"-i", rtpCapMediaDir + "/h265_aac.mp4"}, codecArgs: rtpCapVideoCopy},
	{name: "h265_large", input: []string{"-framerate", "15", "-i", rtpCapMediaDir + "/h265_noisy_320x240_15.h265"}, codecArgs: rtpCapVideoCopy},
	{name: "h265_mtu600", input: []string{"-framerate", "15", "-i", rtpCapMediaDir + "/h265_noisy_320x240_15.h265"}, codecArgs: rtpCapVideoCopy,
		config: rtpCapConf("rtp", "videoMtuSize", "600")},
	{name: "aac_8000", input: []string{"-i", rtpCapMediaDir + "/aac_8000.aac"}, codecArgs: rtpCapAudioCopy},
	{name: "aac_44100", input: []string{"-i", rtpCapMediaDir + "/aac_44100.aac"}, codecArgs: rtpCapAudioCopy},
	{name: "aac_48000", input: []string{"-i", rtpCapMediaDir + "/aac_48000.aac"}, codecArgs: rtpCapAudioCopy},
	{name: "aac_mtu100", input: []string{"-i", rtpCapMediaDir + "/aac_44100.aac"}, codecArgs: rtpCapAudioCopy,
		config: rtpCapConf("rtp", "audioMtuSize", "100")},
	{name: "g711a", input: []string{"-i", rtpCapMediaDir + "/g711_alaw.wav"}, codecArgs: rtpCapAudioCopy},
	{name: "g711u", input: []string{"-i", rtpCapMediaDir + "/g711_ulaw.wav"}, codecArgs: rtpCapAudioCopy},
	{name: "g711a_mtu100", input: []string{"-i", rtpCapMediaDir + "/g711_alaw.wav"}, codecArgs: rtpCapAudioCopy,
		config: rtpCapConf("rtp", "audioMtuSize", "100")},
}

// rtpCapVideoCopy 和 rtpCapAudioCopy 是只推视频、只推音频的 ffmpeg 输出参数（原样复制，不转码）。
var (
	rtpCapVideoCopy = []string{"-an", "-c:v", "copy"}
	rtpCapAudioCopy = []string{"-vn", "-c:a", "copy"}
)

// rtpCapConf 生成单项配置覆盖。
func rtpCapConf(section, key, value string) []harness.ConfigOverlay {
	return []harness.ConfigOverlay{{Section: section, Key: key, Value: value}}
}

// TestRTP_packetizeGolden 把样片推给官方版，用 TCP 交织方式拉 RTSP，把收到的每个 RTP 包记成金样。
// 拉流端先连上再等流出现，保证从第一帧开始收，抓到的内容可重复。
func TestRTP_packetizeGolden(t *testing.T) {
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target != harness.TargetOracle {
		harness.PendingGo(t, "ZLM-31", "实现 RTSP 服务端后，让 Go 版也跑这些用例并删除本行")
	}
	for _, c := range rtpCapCases {
		t.Run(c.name, func(t *testing.T) {
			got := captureRTP(t, c)
			checkRTPGolden(t, c.name, got)
		})
	}
}

// captureRTP 启动官方版，先开拉流连接等流，再用 ffmpeg 推样片，返回抓到的结果。
func captureRTP(t *testing.T, c rtpCapCase) *rtpCapResult {
	t.Helper()
	overlays := append([]harness.ConfigOverlay{{Section: "protocol", Key: "add_mute_audio", Value: "0"}}, c.config...)
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: overlays})
	ctx, cancel := context.WithTimeout(context.Background(), rtpCapPushTimeout)
	defer cancel()
	resCh := make(chan *rtpCapResult, 1)
	errCh := make(chan error, 1)
	rtspAddr := fmt.Sprintf("127.0.0.1:%d", srv.Ports().RTSP)
	go func() {
		res, err := pullRTP(ctx, rtspAddr, "rtsp://"+rtspAddr+"/live/cap")
		if err != nil {
			errCh <- err
			return
		}
		resCh <- res
	}()
	url := fmt.Sprintf("rtmp://127.0.0.1:%d/live/cap", srv.Ports().RTMP)
	args := append([]string{"-v", "error", "-re"}, c.input...)
	args = append(args, c.codecArgs...)
	args = append(args, "-f", "flv", url)
	if out, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("推流失败: %v\n%s", err, out)
	}
	select {
	case res := <-resCh:
		return res
	case err := <-errCh:
		t.Fatalf("拉流失败: %v", err)
	case <-ctx.Done():
		t.Fatal("等拉流结束超时")
	}
	return nil
}

// pullRTP 连上 RTSP 服务，反复 DESCRIBE 直到流出现，然后 SETUP 全部轨道、PLAY，收包直到流结束。
func pullRTP(ctx context.Context, addr, url string) (*rtpCapResult, error) {
	p, sdpText, base, err := describeWhenReady(ctx, addr, url)
	if err != nil {
		return nil, err
	}
	defer p.Close() // 尽力清理：抓包结束后的连接收尾
	sdp := rtsp.ParseSDP(sdpText)
	res := &rtpCapResult{SDP: sdpText}
	var mediaTracks []*rtsp.SDPTrack
	for _, tr := range sdp.Tracks[1:] {
		mediaTracks = append(mediaTracks, tr)
	}
	channels := map[int]int{}
	for i, tr := range mediaTracks {
		ch, err := p.Setup(joinControl(base, tr.Control), i*2)
		if err != nil {
			return nil, err
		}
		channels[ch] = i
		res.Tracks = append(res.Tracks, rtpCapTrack{Control: tr.Control, Codec: tr.Codec, clock: tr.SampleRate})
	}
	if err := p.Play(base); err != nil {
		return nil, err
	}
	return res, readRTPUntilIdle(p, res, channels)
}

// describeWhenReady 反复建连并 DESCRIBE，直到官方版返回 200（流已经出现）；超过 rtpCapDescribeWait 报错。
func describeWhenReady(ctx context.Context, addr, url string) (*rtspwire.Player, string, string, error) {
	deadline := time.Now().Add(rtpCapDescribeWait)
	var last error
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return nil, "", "", ctx.Err()
		}
		p, err := rtspwire.NewPlayer(addr, url)
		if err == nil {
			sdp, base, derr := p.Describe()
			if derr == nil {
				return p, sdp, base, nil
			}
			last = derr
			if cerr := p.Close(); cerr != nil {
				last = errors.Join(last, cerr)
			}
		} else {
			last = err
		}
		time.Sleep(rtpCapDescribeRetry) // 轮询间隔，总期限由 deadline 限定
	}
	return nil, "", "", fmt.Errorf("流一直没有出现: %w", last)
}

// joinControl 把轨道的 control 属性拼成 SETUP 地址：绝对地址直接用，否则接在 base 后面。
func joinControl(base, control string) string {
	if strings.HasPrefix(control, "rtsp://") {
		return control
	}
	return strings.TrimSuffix(base, "/") + "/" + control
}

// readRTPUntilIdle 读交织包，按 channels（RTP 通道号到轨道序号）把 RTP 包记到各轨（RTCP 通道不在表里，自然被忽略），
// 对端关闭或 rtpCapIdle 内没有新包就结束，最后把每轨归一化。
func readRTPUntilIdle(p *rtspwire.Player, res *rtpCapResult, channels map[int]int) error {
	for {
		f, err := p.ReadFrame(rtpCapIdle)
		if err != nil {
			var ne net.Error
			if errors.Is(err, io.EOF) || errors.As(err, &ne) && ne.Timeout() {
				for i := range res.Tracks {
					res.Tracks[i].normalize()
				}
				return nil
			}
			return err
		}
		idx, ok := channels[f.Channel]
		if !ok || len(f.Data) < 12 {
			continue
		}
		tr := &res.Tracks[idx]
		tr.raw = append(tr.raw, rtpCapRaw{
			seq:     uint16(f.Data[2])<<8 | uint16(f.Data[3]),
			ts:      uint32(f.Data[4])<<24 | uint32(f.Data[5])<<16 | uint32(f.Data[6])<<8 | uint32(f.Data[7]),
			marker:  f.Data[1]&0x80 != 0,
			pt:      int(f.Data[1] & 0x7f),
			payload: f.Data[12:],
		})
	}
}

// rtpCapAudioSkipMS 是音频轨开头丢掉的时长（毫秒）。拉流端连上的时刻比第一帧晚几十毫秒，
// 开头缺几个包是随机的；丢掉头 500 毫秒后，剩下的包在每次运行里都完全相同。
const rtpCapAudioSkipMS = 500

// normalize 去掉每次运行里不一样的开头，再把序号和时间戳换成相对第一个保留包的增量。
// 视频从第一个带参数集（SPS 或 VPS）的包开始：官方版在每个关键帧前都补发参数集，
// 而参数集前面的 SEI 包是否收到取决于连上的时机；音频丢掉头 rtpCapAudioSkipMS 毫秒。
func (tr *rtpCapTrack) normalize() {
	start := 0
	if tr.Codec == "H264" || tr.Codec == "H265" {
		start = len(tr.raw)
		for i, r := range tr.raw {
			if startsWithParamSet(tr.Codec, r.payload) {
				start = i
				break
			}
		}
	} else {
		for start < len(tr.raw) && int64(tr.raw[start].ts)*1000 < rtpCapAudioSkipMS*int64(tr.clock) {
			start++
		}
	}
	tr.raw = tr.raw[start:]
	if len(tr.raw) == 0 {
		return
	}
	first := tr.raw[0]
	tr.FirstTS = first.ts
	for _, r := range tr.raw {
		tr.Packets = append(tr.Packets, rtpCapPacket{
			Marker: r.marker, PT: r.pt,
			SeqDiff: int(r.seq - first.seq), TSDiff: int64(int32(r.ts - first.ts)),
			Payload: hexOf(r.payload),
		})
	}
}

// startsWithParamSet 判断一个 RTP 负载是不是参数集：H264 是单 NAL 的 SPS（7）或 STAP-A 里第一个 NAL 是 SPS，
// H265 是单 NAL 的 VPS（32）或 AP 里第一个 NAL 是 VPS。
func startsWithParamSet(codec string, p []byte) bool {
	if len(p) < 1 {
		return false
	}
	if codec == "H264" {
		t := p[0] & 0x1f
		return t == 7 || t == 24 && len(p) > 3 && p[3]&0x1f == 7
	}
	t := p[0] >> 1 & 0x3f
	return t == 32 || t == 48 && len(p) > 4 && p[4]>>1&0x3f == 32
}

// hexOf 把字节转成十六进制文本，金样用文本便于审查和比对。
func hexOf(b []byte) string { return fmt.Sprintf("%x", b) }

// checkRTPGolden 录制模式写金样，否则读金样并要求 JSON 文本完全相同。
func checkRTPGolden(t *testing.T, name string, got *rtpCapResult) {
	t.Helper()
	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(rtpCapGoldenDir, name+".json")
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
		t.Fatalf("没有金样 %s，请先用 ZLM_TARGET=oracle ZLM_RECORD=1 录制: %v", path, err)
	}
	if string(want) != string(raw) {
		t.Fatalf("抓到的 RTP 包和金样 %s 不一致（长度 %d 对 %d）", path, len(raw), len(want))
	}
}
