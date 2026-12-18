package mediadiff_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/capture"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

const (
	// streamApp、streamName 是推流用的应用名和流名。
	streamApp  = "live"
	streamName = "mediadiff"
	// captureFrames 是每次抓流抓的视频帧数（15 帧每秒，约 2 秒，覆盖两个关键帧间隔）。
	captureFrames = 30
	// onlineTimeout 是等推流在服务端上线的最长时间。
	onlineTimeout = 60 * time.Second
	// crossProtocolTimestampTolMs 是跨协议比较时 PTS/DTS 允许的误差（毫秒）：TS 的时间基是 90kHz，换算成毫秒会差 1 毫秒内的舍入。
	crossProtocolTimestampTolMs = 2
	// crossProtocolDurationTolMs 是跨协议比较时总时长允许的误差（毫秒），原因同上。
	crossProtocolDurationTolMs = 5
	// captureTimeout 是单次抓流的最长时间。
	captureTimeout = 60 * time.Second
)

// startOracleWithStream 启动官方版服务，推一路 H.264 + AAC 的 RTMP 流并等它上线，返回服务和三种协议的拉流地址。
// 只有 ZLM_TARGET=oracle 时才运行：本测试验证 mediadiff 对真实服务输出的判断，不依赖 Go 版实现。
func startOracleWithStream(t *testing.T) (flv, rtmp, ts string, others map[string]string) {
	t.Helper()
	if target, err := harness.TargetFromEnv(); err != nil || target != harness.TargetOracle {
		t.Skip("需要 ZLM_TARGET=oracle")
	}
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{})
	ports := srv.Ports()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	rtmp = fmt.Sprintf("rtmp://127.0.0.1:%d/%s/%s", ports.RTMP, streamApp, streamName)
	pusher, err := harness.PushRTMP(ctx, rtmp, harness.StreamSpec{Video: "h264", Audio: "aac"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pusher.Stop(); err != nil {
			t.Errorf("停止推流: %v\n%s", err, pusher.Logs())
		}
	})
	flv = fmt.Sprintf("http://127.0.0.1:%d/%s/%s.live.flv", ports.HTTP, streamApp, streamName)
	ts = fmt.Sprintf("http://127.0.0.1:%d/%s/%s.live.ts", ports.HTTP, streamApp, streamName)
	others = map[string]string{
		"hls.ts":   fmt.Sprintf("http://127.0.0.1:%d/%s/%s/hls.m3u8", ports.HTTP, streamApp, streamName),
		"fmp4.mp4": fmt.Sprintf("http://127.0.0.1:%d/%s/%s.live.mp4", ports.HTTP, streamApp, streamName),
		"rtsp.ts":  fmt.Sprintf("rtsp://127.0.0.1:%d/%s/%s", ports.RTSP, streamApp, streamName),
	}
	deadline := time.Now().Add(onlineTimeout)
	for {
		if _, err := harness.Probe(ctx, flv, 10*time.Second); err == nil {
			return flv, rtmp, ts, others
		} else if time.Now().After(deadline) {
			t.Fatalf("推流 %v 内没有上线: %v\n%s", onlineTimeout, err, pusher.Logs())
		}
		time.Sleep(500 * time.Millisecond) // 等推流上线的轮询间隔；有 deadline 兜底
	}
}

// grab 抓一段流写进临时目录，再用 ffprobe 读成 Media。
func grab(t *testing.T, url, name string, withData bool) *probe.Media {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), captureTimeout)
	defer cancel()
	out := filepath.Join(t.TempDir(), name)
	if err := capture.Run(ctx, capture.Source{URL: url, Frames: captureFrames, Output: out}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatal(err)
	}
	m, err := probe.Run(ctx, out, probe.Options{ShowData: withData})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// TestOracle_liveStream 对官方版的同一路直播流：
// 1. 用 HTTP-FLV 连抓两次，视频轨参数与逐帧信息必须完全一致（容差全 0）；
// 2. 用 HTTP-FLV、RTMP、HTTP-TS 三种协议抓，视频轨参数与逐帧时间戳一致（音频逐帧只记录不断言，TS 的音频包数会因封装不同而少几个）；
// 3. TS 连抓两次一致，且关键帧前带齐 SPS/PPS；
// 4. HLS、HTTP-fMP4、RTSP 各抓一次也能解析，视频编码与宽高和 HTTP-FLV 一致（起点和封装不同，不比逐帧）；
// 5. 故意把一边的视频时间戳平移，mediadiff 必须报出差异（保证判断不是永远通过）。
func TestOracle_liveStream(t *testing.T) {
	flvURL, rtmpURL, tsURL, others := startOracleWithStream(t)
	a := grab(t, flvURL, "a.flv", true)
	b := grab(t, flvURL, "b.flv", true)
	t.Run("同协议连抓两次", func(t *testing.T) { sameProtocol(t, a, b) })
	t.Run("跨协议", func(t *testing.T) { crossProtocol(t, a, rtmpURL, tsURL) })
	t.Run("TS连抓两次且关键帧带参数集", func(t *testing.T) { tsInband(t, tsURL) })
	t.Run("HLS、fMP4、RTSP也能抓并解析", func(t *testing.T) { otherProtocols(t, a, others) })
	t.Run("平移时间戳必须被发现", func(t *testing.T) { shiftDetected(t, a, b) })
}

// sameProtocol 同一协议连抓两次的视频必须没有任何差异。
func sameProtocol(t *testing.T, a, b *probe.Media) {
	r := mediadiff.Compare(a, b, mediadiff.Options{Only: "video", RequireInbandConfig: true, FrameRateTolerance: 1})
	t.Logf("FLV vs FLV:\n%s", r.String())
	if !r.Equal() {
		t.Fatalf("同一路流连抓两次应当一致:\n%s", r.String())
	}
}

// crossProtocol 用 RTMP 和 TS 各抓一次，与 FLV 比较视频；参数集不比（FLV/RTMP 把 SPS/PPS 放在序列头里，包内不带，TS 每个关键帧前都带）。
func crossProtocol(t *testing.T, a *probe.Media, rtmpURL, tsURL string) {
	video := mediadiff.Options{Only: "video", FrameRateTolerance: 1, TimestampToleranceMs: crossProtocolTimestampTolMs, DurationToleranceMs: crossProtocolDurationTolMs}
	audio := mediadiff.Options{Only: "audio", TimestampToleranceMs: crossProtocolTimestampTolMs, DurationToleranceMs: crossProtocolDurationTolMs}
	for _, c := range []struct{ name, url, file string }{{"rtmp", rtmpURL, "x.flv"}, {"ts", tsURL, "x.ts"}} {
		m := grab(t, c.url, c.file, false)
		r := mediadiff.Compare(a, m, video)
		t.Logf("FLV vs %s（视频）:\n%s", c.name, r.String())
		if !r.Equal() {
			t.Errorf("HTTP-FLV 与 %s 的视频应当一致:\n%s", c.name, r.String())
		}
		t.Logf("FLV vs %s（音频）:\n%s", c.name, mediadiff.Compare(a, m, audio).String())
	}
}

// tsInband TS 连抓两次一致，并且首个关键帧带齐 SPS/PPS。
func tsInband(t *testing.T, tsURL string) {
	x, y := grab(t, tsURL, "x.ts", true), grab(t, tsURL, "y.ts", true)
	r := mediadiff.Compare(x, y, mediadiff.Options{Only: "video", RequireInbandConfig: true, FrameRateTolerance: 1})
	t.Logf("TS vs TS:\n%s", r.String())
	if !r.Equal() {
		t.Fatalf("同一路流 TS 连抓两次应当一致:\n%s", r.String())
	}
	if ok, err := probe.HasParameterSets("h264", x.PacketsOf(0)[0].Data); err != nil || !ok {
		t.Fatalf("TS 首个关键帧应当带 SPS/PPS: %v %v", ok, err)
	}
}

// shiftDetected 把 b 的视频时间戳从第 5 帧起平移 40 毫秒，mediadiff 必须报出差异。
func shiftDetected(t *testing.T, a, b *probe.Media) {
	shifted := *b
	shifted.Packets = append([]probe.Packet(nil), b.Packets...)
	for i := range shifted.Packets {
		if shifted.Packets[i].Stream == 0 && i > 3 {
			shifted.Packets[i].DTSMs += 40
		}
	}
	if mediadiff.Compare(a, &shifted, mediadiff.Options{Only: "video"}).Equal() {
		t.Fatal("平移后的时间戳应当被发现")
	}
}

// otherProtocols 用 HLS、HTTP-fMP4、RTSP 各抓一次：必须能解析出视频帧，视频编码与宽高和 HTTP-FLV 一致。
// 这三种协议的起点和封装与 FLV 不同，逐帧时间戳不比。others 的键是输出文件名，值是地址。
func otherProtocols(t *testing.T, a *probe.Media, others map[string]string) {
	for file, url := range others {
		m := grab(t, url, file, false)
		if len(m.PacketsOf(0)) == 0 {
			t.Fatalf("%s 没有抓到视频帧", file)
		}
		r := mediadiff.Compare(a, m, mediadiff.Options{Only: "video", SkipFramesA: len(a.PacketsOf(0)), SkipFramesB: len(m.PacketsOf(0)), FrameRateTolerance: 1, DurationToleranceMs: 1 << 30})
		t.Logf("FLV vs %s（只比轨道参数）:\n%s", file, r.String())
		if !r.Equal() {
			t.Errorf("%s 的视频轨参数应当与 HTTP-FLV 一致:\n%s", file, r.String())
		}
	}
}
