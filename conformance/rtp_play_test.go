package conformance

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

const (
	// gbPlayStream 让同一台服务在关流后重用相同名字和端口。
	gbPlayStream = "gb118"
	// gbPublishPath 只给当前推流设置协议开关，避免重启影响端口复用。
	gbPublishPath = "/index/hook/on_publish"
	// gbPlayWait 限制本机探测时间，异常连接也能结束。
	gbPlayWait = 12 * time.Second
	// gbSampleRate 对应仓库中单声道的 AAC 样片。
	gbSampleRate = 48000
	// gbMinAudio 保证最短的 WebSocket 样本也至少含有 100 毫秒可解码的音频。
	gbMinAudio = gbSampleRate / 10
)

// gbPSPackets 取无 B 帧的视频，避免给只有单时间戳的测试封包器输入带重排的视频。
// 线性封装 24 秒素材，UDP 和 TCP 用完全相同的字节。
func gbPSPackets(t *testing.T) [][]byte {
	t.Helper()
	return gbPSPacketsCodec(t, "h264")
}

// gbPSPacketsCodec 使用真实无重排视频和AAC样片，按测试编码封装PS。
func gbPSPacketsCodec(t *testing.T, codec string) [][]byte {
	t.Helper()
	return gbPSPacketsRepeat(t, codec, 12)
}

// gbPSPacketsRepeat 指定同一无重排样片的连续重复次数，长时测试不重置 RTP/PS 时钟。
func gbPSPacketsRepeat(t *testing.T, codec string, repetitions int) [][]byte {
	t.Helper()
	bsf, format, stream, split := "h264_mp4toannexb", "h264", mpegps.StreamH264, rtptest.H264AccessUnits
	if codec == "h265" {
		bsf, format, stream, split = "hevc_mp4toannexb", "hevc", mpegps.StreamH265, rtptest.H265AccessUnits
	}
	video, err := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-i", "../testdata/media/"+codec+"_aac_nob.mp4", "-an", "-c:v", "copy", "-bsf:v", bsf, "-f", format, "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../testdata/media/aac_48000.aac")
	if err != nil {
		t.Fatal(err)
	}
	a := &rtptest.Audio{Stream: mpegps.StreamAAC, SampleRate: gbSampleRate}
	for len(data) > 0 {
		n := media.AACFrameLength(data)
		if n < media.ADTSHeaderLen || n > len(data) {
			t.Fatalf("ADTS 长度错误 %d", n)
		}
		a.ADTS = append(a.ADTS, data[:n])
		data = data[n:]
	}
	pkts, err := rtptest.PSRTP(slices.Repeat(split(video), repetitions), rtptest.Options{FPS: 15, SSRC: 118, Audio: a, VideoStream: stream})
	if err != nil {
		t.Fatal(err)
	}
	return pkts
}

// gbPush 按 90 kHz 的 RTP 时钟发包，避免一次突发写入导致 UDP 丢包。
// 返回的停止函数等待发送协程退出，避免上一轮的包落进复用的端口。
func gbPush(t *testing.T, network string, port int, pkts [][]byte) func() {
	t.Helper()
	return gbPushWithExpectedStop(t, network, port, pkts, nil)
}

// gbPushWithExpectedStop 仅在测试明确进入正常停流阶段时允许发送连接被服务端断开。
func gbPushWithExpectedStop(t *testing.T, network string, port int, pkts [][]byte, expectedStop *atomic.Bool) func() {
	t.Helper()
	conn, err := net.DialTimeout(network, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), gbPlayWait)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		start := time.Now()
		for _, p := range pkts {
			stamp := binary.BigEndian.Uint32(p[4:])
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(start.Add(time.Duration(stamp) * time.Second / 90000))):
			}
			if network == "tcp" {
				p = rtptest.TCPFrame(p)
			}
			if _, err := conn.Write(p); err != nil {
				if ctx.Err() == nil && (expectedStop == nil || !expectedStop.Load()) {
					t.Errorf("国标推流中断 %v", err)
				}
				return
			}
		}
	}()
	return sync.OnceFunc(func() {
		cancel()
		_ = conn.Close() // 尽力清理：中断正在写的推流连接
		<-done
	})
}

// gbPlaybackURLs 与播放器使用同一组外部入口，HTTP-FLV 和 WS-FLV 共用 RTMP 输出。
func gbPlaybackURLs(srv harness.Server) map[string]string {
	path := "/rtp/" + gbPlayStream
	http := srv.HTTPBaseURL() + path
	return map[string]string{
		"rtsp":     "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + path,
		"rtmp":     "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + path,
		"rtmps":    "rtmps://" + harness.ServerAddr(srv, srv.Ports().Shell) + path,
		"http-flv": http + ".live.flv",
		"ws-flv":   "ws://" + harness.ServerAddr(srv, srv.Ports().HTTP) + path + ".live.flv",
		"hls":      http + "/hls.m3u8",
		"hls.fmp4": http + "/hls.fmp4.m3u8",
	}
}

// gbProbe 让 ffprobe 解码真实帧，WebSocket 先按完整 FLV 标签取样再交给同一个解码器。
func gbProbe(ctx context.Context, name, url string) ([]byte, error) {
	args := []string{"-v", "error", "-analyzeduration", "500000", "-read_intervals", "%+1.5", "-show_entries", "frame=media_type,best_effort_timestamp_time,width,height,nb_samples:stream=codec_name,sample_rate,channels", "-of", "json"}
	if name == "rtsp" {
		args = append(args, "-rtsp_transport", "tcp")
	}
	if name == "rtmps" {
		args = append(args, "-tls_verify", "0")
	}
	var sample []byte
	if name == "ws-flv" {
		c, _, err := websocket.Dial(ctx, url, nil)
		if err != nil {
			return nil, err
		}
		defer func() { _ = c.CloseNow() }() // 尽力清理：采样结束立即断开
		sample, err = flvClip(websocket.NetConn(ctx, c, websocket.MessageBinary))
		if err != nil {
			return nil, err
		}
		url = "pipe:0"
	}
	cmd := exec.CommandContext(ctx, "ffprobe", append(args, url)...)
	cmd.Stdin = bytes.NewReader(sample)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || stderr.Len() != 0 {
		return nil, fmt.Errorf("%v %s", err, stderr.String())
	}
	return out, nil
}

// gbSample 用实际解出的音视频帧计算采样时长。起播点由接入时机决定，不固定首帧时间戳或帧数。
type gbSample struct {
	Streams []struct {
		Codec    string `json:"codec_name"`
		Rate     string `json:"sample_rate"`
		Channels int
	}
	Frames []struct {
		Kind          string  `json:"media_type"`
		Time          float64 `json:"best_effort_timestamp_time,string"`
		Width, Height int
		Samples       int `json:"nb_samples"`
	}
}

// gbCheckFrames 统计解码后的两轨数据，防止只有声明而没有可播放媒体。
func gbCheckFrames(t *testing.T, name string, out []byte) {
	t.Helper()
	gbCheckFramesCodec(t, name, out, "h264")
}

// gbCheckFramesCodec 校验指定视频编码与AAC真实解码后的帧和时长。
func gbCheckFramesCodec(t *testing.T, name string, out []byte, codec string) {
	t.Helper()
	var doc gbSample
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Error(err)
		return
	}
	var video, audio bool
	for _, s := range doc.Streams {
		video = video || s.Codec == codec
		audio = audio || s.Codec == "aac" && s.Rate == strconv.Itoa(gbSampleRate) && s.Channels == 1
	}
	var v, a, samples int
	var first, last float64
	for _, f := range doc.Frames {
		if f.Kind == "video" && f.Width == 320 && f.Height == 240 {
			if v == 0 {
				first = f.Time
			}
			v++
			last = f.Time
		}
		if f.Kind == "audio" && f.Samples > 0 {
			// 两端都从第一个切片开播，PS 首帧从零开始。漏掉等待视频合帧期间的音频会使这里晚约 171 毫秒。
			if a == 0 && name == "hls.fmp4" && f.Time != 0 {
				t.Errorf("首片 AAC 起点 %.3fs，期望 0s", f.Time)
			}
			a++
			samples += f.Samples
		}
	}
	t.Logf("%s 视频 %d 帧 320x240 %.3fs，音频 %d 帧 %.3fs，轨道 %v", name, v, last-first, a, float64(samples)/gbSampleRate, doc.Streams)
	if !video || !audio || v < flvVideoFrames || samples < gbMinAudio || last <= first {
		t.Errorf("%s 双轨解码不完整", name)
	}
}

// gbPlayers 同时播放所有入口，关闭时仍验证 HLS-TS 可用，排除源本身没有数据的情况。
func gbPlayers(t *testing.T, srv harness.Server, enabled bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), gbPlayWait)
	defer cancel()
	var wg sync.WaitGroup
	for name, url := range gbPlaybackURLs(srv) {
		wg.Go(func() {
			out, err := gbProbe(ctx, name, url)
			if !enabled && name != "hls" {
				t.Logf("%s 关闭后探测结果 %v", name, err)
				if err == nil || ctx.Err() != nil {
					t.Errorf("%s 关闭后没有明确拒绝播放 %v", name, err)
				}
				return
			}
			if err != nil {
				t.Errorf("%s 解码失败 %v", name, err)
				return
			}
			gbCheckFrames(t, name, out)
		})
	}
	wg.Wait()
}

// gbWaitSchemas 等待首片写出或所有输出注销，检查同一流下完整的协议列表。
func gbWaitSchemas(t *testing.T, srv harness.Server, want ...string) {
	t.Helper()
	var got []string
	deadline := time.After(gbPlayWait)
	for {
		res := shellAPI(t, srv, "getMediaList", "app", "rtp", "stream", gbPlayStream)
		if res["code"] != float64(0) {
			t.Fatalf("查询流失败 %v", res)
		}
		got = got[:0]
		if rows, ok := res["data"].([]any); ok {
			for _, r := range rows {
				got = append(got, r.(map[string]any)["schema"].(string))
			}
		}
		slices.Sort(got)
		if slices.Equal(got, want) {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("协议列表 %v，期望 %v", got, want)
		case <-time.After(rtpPollInterval):
		}
	}
}

// gbRecord 在注销后按录像完成回调取文件，确认文件属于这一路国标推流并能解码。
func gbRecord(t *testing.T, srv harness.Server, h *harness.HookServer) {
	calls, err := h.WaitFor(recordHookPath, 1, gbPlayWait)
	if err != nil {
		t.Fatal(err)
	}
	var msg struct {
		URL string `json:"url"`
	}
	if err = json.Unmarshal(calls[0].Body, &msg); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(msg.URL, "record/rtp/"+gbPlayStream+"/") || !filepath.IsLocal(msg.URL) {
		t.Fatalf("录像路径错误 %s", msg.URL)
	}
	ctx, cancel := context.WithTimeout(t.Context(), gbPlayWait)
	defer cancel()
	path := filepath.Join(t.TempDir(), "gb.mp4")
	if err = srv.CopyFrom(ctx, recordRootDir+"/"+msg.URL, path); err != nil {
		t.Fatal(err)
	}
	out, err := gbProbe(ctx, "mp4", path)
	if err != nil {
		t.Fatal(err)
	}
	gbCheckFrames(t, "mp4", out)
}

// TestRTP_GBPlayback 用同一份 PS 先关闭部分输出，再复用原端口全开，验证不依赖上一轮的播放器缓存。
func TestRTP_GBPlayback(t *testing.T) {
	harness.RequireFFmpeg(t)
	pkts := gbPSPackets(t)
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target.External() {
		t.Skip("需要独立的 RTP 监听端口和推流 Hook")
	}
	for _, network := range []string{"udp", "tcp"} {
		t.Run(network, func(t *testing.T) {
			h := harness.StartHookServer(t)
			srv := harness.StartServer(t, harness.StartOptions{EnableRTMPS: true, Hook: h, HookNames: []string{"on_publish", "on_record_mp4"}, ExtraOverlays: []harness.ConfigOverlay{
				hlsOverlay("protocol", "enable_ts", "0"), hlsOverlay("protocol", "enable_fmp4", "0"),
				hlsOverlay("protocol", "hls_save_path", "./www"), hlsOverlay("hls", "segDur", "1"),
				hlsOverlay("general", "maxStreamWaitMS", "1000"),
			}})
			port := "0"
			for _, on := range []bool{false, true} {
				port = gbPlaybackRound(t, srv, h, network, gbRound{port: port, on: on, pkts: pkts})
			}
			gbRecord(t, srv, h)
			if network == "udp" {
				gbReject(t, srv, h)
			}
		})
	}
}

// gbReject 用一条全新的流验证拒绝发布后没有输出，防止误把上一轮缓存当成鉴权结果。
func gbReject(t *testing.T, srv harness.Server, h *harness.HookServer) {
	const stream = "deny118"
	h.SetHandler(gbPublishPath, harness.HookHandler{StatusCode: 200, Body: []byte(`{"code":1,"msg":"denied"}`)})
	res := shellAPI(t, srv, "openRtpServer", "stream_id", stream, "port", "0")
	got, ok := res["port"].(float64)
	if !ok || got == 0 {
		t.Fatalf("拒绝用例启动失败 %v", res)
	}
	rtpSend(t, rtpUDPConn(t, int(got)), rtpPackets(t, 118), false)
	calls, err := h.WaitFor(gbPublishPath, 3, gbPlayWait)
	if err != nil || !bytes.Contains(calls[2].Body, []byte(stream)) {
		t.Fatalf("未收到拒绝用例的推流鉴权 %v", err)
	}
	until := time.After(rtpNegativeWindow)
	for {
		r := shellAPI(t, srv, "getMediaList", "app", "rtp", "stream", stream)
		if r["code"] != float64(0) || r["data"] != nil {
			t.Fatalf("拒绝后仍可播放 %v", r)
		}
		select {
		case <-until:
			shellAPI(t, srv, "closeRtpServer", "stream_id", stream)
			return
		case <-time.After(rtpPollInterval):
		}
	}
}

// gbRound 指定每一轮的端口和转协议开关，保证两轮输入字节一致。
type gbRound struct {
	port string
	on   bool
	pkts [][]byte
}

// gbPlaybackRound 从发布鉴权、解码到注销都使用同一流名，确保端口回收后可重开。
func gbPlaybackRound(t *testing.T, srv harness.Server, h *harness.HookServer, network string, r gbRound) string {
	on, port, pkts := r.on, r.port, r.pkts
	body := fmt.Sprintf(`{"code":0,"enable_rtsp":%t,"enable_rtmp":%t,"enable_hls_fmp4":%t,"enable_mp4":%t,"enable_hls":true}`, on, on, on, on)
	h.SetHandler(gbPublishPath, harness.HookHandler{StatusCode: 200, Body: []byte(body)})
	res := shellAPI(t, srv, "openRtpServer", "stream_id", gbPlayStream, "port", port, "tcp_mode", senderFlag(network == "tcp"))
	got, ok := res["port"].(float64)
	if !ok || got == 0 || port != "0" && port != fmt.Sprint(got) {
		t.Fatalf("开端口 %s 失败 %v", port, res)
	}
	port = fmt.Sprint(got)
	stop := gbPush(t, network, int(got), pkts)
	t.Cleanup(stop)
	if on {
		gbWaitSchemas(t, srv, "hls", "hls.fmp4", "rtmp", "rtsp")
	} else {
		gbWaitSchemas(t, srv, "hls")
	}
	if info := shellAPI(t, srv, "getRtpInfo", "stream_id", gbPlayStream); info["exist"] != true {
		t.Errorf("正在推流但无法查询来源 %v", info)
	}
	gbPlayers(t, srv, on)
	stop()
	shellAPI(t, srv, "closeRtpServer", "stream_id", gbPlayStream)
	gbWaitSchemas(t, srv)
	if info := shellAPI(t, srv, "getRtpInfo", "stream_id", gbPlayStream); info["exist"] != false {
		t.Errorf("已停流但仍能查询来源 %v", info)
	}
	return port
}
