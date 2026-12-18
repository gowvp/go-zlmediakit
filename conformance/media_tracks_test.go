package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// mediaTracksStreamTimeout 是等一条推流的全部轨道就绪的最长时间。
	mediaTracksStreamTimeout = 40 * time.Second
	// mediaTracksPollInterval 是轮询 getMediaInfo 的间隔。
	mediaTracksPollInterval = 200 * time.Millisecond
	// mediaTracksMinFrames 是每条轨道至少收到的帧数，保证统计字段已经有值再取样。
	mediaTracksMinFrames = 5
)

// mediaTracksStreams 是推流用例：每条流推到 live/<stream>，覆盖 H264、H265、AAC、G711A、G711U。
var mediaTracksStreams = []struct {
	stream string
	spec   harness.StreamSpec
}{
	{"h264_aac", harness.StreamSpec{Video: "h264", Audio: "aac", Width: 320, Height: 240, FPS: 15, SampleRate: 44100}},
	{"h265_g711a", harness.StreamSpec{Video: "h265", Audio: "g711a", Width: 640, Height: 360, FPS: 25}},
	{"h264_g711u", harness.StreamSpec{Video: "h264", Audio: "g711u", Width: 1280, Height: 720, FPS: 30}},
	{"aac_48000", harness.StreamSpec{Audio: "aac", SampleRate: 48000}},
}

// waitTracksReady 轮询 getMediaInfo，直到这条流的所有轨道都就绪且至少收到 mediaTracksMinFrames 帧。
func waitTracksReady(t *testing.T, srv harness.Server, stream string) {
	t.Helper()
	q := url.Values{"secret": {srv.Secret()}, "schema": {"rtmp"}, "vhost": {"__defaultVhost__"}, "app": {"live"}, "stream": {stream}}
	api := srv.HTTPBaseURL() + "/index/api/getMediaInfo?" + q.Encode()
	deadline := time.Now().Add(mediaTracksStreamTimeout)
	for time.Now().Before(deadline) {
		if tracksReady(api) {
			return
		}
		time.Sleep(mediaTracksPollInterval) // 轮询间隔，不是等结果：就绪由返回内容判断，上面有总超时
	}
	t.Fatalf("流 %s 的轨道在 %v 内没有就绪", stream, mediaTracksStreamTimeout)
}

// tracksReady 请求一次 getMediaInfo，判断是否已有流且全部轨道就绪、帧数足够。
func tracksReady(api string) bool {
	resp, err := http.Get(api)
	if err != nil {
		return false
	}
	defer func() {
		_ = resp.Body.Close() // 尽力清理：只读响应体
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return false
	}
	var r struct {
		Code   int `json:"code"`
		Tracks []struct {
			Ready  bool   `json:"ready"`
			Frames uint64 `json:"frames"`
		} `json:"tracks"`
	}
	if json.Unmarshal(body, &r) != nil || r.Code != 0 || len(r.Tracks) == 0 {
		return false
	}
	for _, tr := range r.Tracks {
		if !tr.Ready || tr.Frames < mediaTracksMinFrames {
			return false
		}
	}
	return true
}

// TestMedia_trackInfo 推 4 条不同编码组合的 RTMP 流，比对 getMediaInfo 里每条轨道的编码、宽高、帧率、
// 采样率、声道、位深和就绪状态。随运行变化的计数、时间、字节数字段用规则列明原因。
// 用 getMediaInfo 而不用 getMediaList：前者总在流所属线程里生成，丢包率字段稳定；
// 后者是否带丢包率取决于请求恰好落在哪个线程，金样会时有时无。
func TestMedia_trackInfo(t *testing.T) {
	harness.PendingGo(t, "ZLM-45", "实现 getMediaInfo 且 RTMP 推流能生成轨道后删除本行")
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{Mutates: "推流 live/h264_aac 等 4 条流"})
	srv := c.Server()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, s := range mediaTracksStreams {
		p, err := harness.PushRTMP(ctx, fmt.Sprintf("rtmp://127.0.0.1:%d/live/%s", srv.Ports().RTMP, s.stream), s.spec)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := p.Stop(); err != nil {
				t.Logf("停止推流进程: %v", err)
			}
		})
	}
	for _, s := range mediaTracksStreams {
		waitTracksReady(t, srv, s.stream)
		c.HTTP(harness.API("getMediaInfo", "schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", s.stream), mediaTrackRules(s.spec.Video != "")...)
	}
}

// volatileRule 构造一条「值随运行变化，只检查形状」的 Shape 规则。
func volatileRule(path, shape, tag, reason string) harness.Rule {
	return harness.Rule{In: harness.InBody, Path: path, Shape: shape, Tag: tag, Reason: reason}
}

// mediaTrackRules 返回 getMediaInfo 里随运行变化的字段规则；轨道的编码、宽高、帧率、采样参数、就绪状态不放宽。
// hasVideo 为真时，轨道数组的第 2 项是视频轨（官方版固定把音频轨排在前面），它的关键帧、GOP 字段也要放宽。
func mediaTrackRules(hasVideo bool) []harness.Rule {
	const num = `[0-9]+`
	rules := []harness.Rule{
		volatileRule("aliveSecond", num, "seconds", "流存活秒数随时间变化"),
		volatileRule("bytesSpeed", num, "speed", "码率随推流节奏变化"),
		volatileRule("createStamp", num, "stamp", "建流时间戳"),
		volatileRule("totalBytes", num, "bytes", "已收字节数取决于取样时刻"),
		volatileRule("originSock.identifier", `[0-9]+-[0-9]+`, "sockid", "连接标识由线程号和 fd 组成"),
		volatileRule("originSock.local_ip", `[0-9.]+`, "ip", "oracle 在容器里，Go 版在本机，地址不同"),
		volatileRule("originSock.local_port", num, "port", "端口由测试台分配"),
		volatileRule("originSock.peer_ip", `[0-9.]+`, "ip", "推流端地址取决于 docker 网络"),
		volatileRule("originSock.peer_port", num, "port", "推流端临时端口"),
		volatileRule("tracks[*].duration", num, "duration", "已收时长取决于取样时刻"),
		volatileRule("tracks[*].frames", num, "frames", "已收帧数取决于取样时刻"),
	}
	rules = append(rules, apiCommonRules()...)
	rules = append(rules, ignoredNumberBodyLengthRule("计数、时间、字节数、端口"))
	if hasVideo {
		rules = append(rules,
			volatileRule("tracks[1].key_frames", num, "frames", "已收关键帧数取决于取样时刻"),
			volatileRule("tracks[1].gop_size", num, "gop", "GOP 大小取决于取样时刻"),
			volatileRule("tracks[1].gop_interval_ms", num, "gop", "GOP 间隔取决于真实时钟"),
		)
	}
	return rules
}

// TestMedia_videoOnlyTracks 只推视频（没有音频轨道）：官方版在等补轨超时后宣布就绪，
// 并按 protocol.add_mute_audio（默认 1）补一路静音 AAC。比对 getMediaInfo 里的轨道个数与每条轨道的参数，
// 验证「视频单轨道 + 静音补音轨」这条可见行为。
func TestMedia_videoOnlyTracks(t *testing.T) {
	harness.PendingGo(t, "ZLM-45", "实现 getMediaInfo 且 RTMP 推流能生成轨道、静音补音轨后删除本行")
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{Mutates: "推流 live/video_only"})
	srv := c.Server()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p, err := harness.PushRTMP(ctx, fmt.Sprintf("rtmp://127.0.0.1:%d/live/video_only", srv.Ports().RTMP),
		harness.StreamSpec{Video: "h264", Width: 320, Height: 240, FPS: 15})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Stop(); err != nil {
			t.Logf("停止推流进程: %v", err)
		}
	})
	waitTracksReady(t, srv, "video_only")
	rules := mediaTrackRules(false)
	const num = `[0-9]+`
	rules = append(rules,
		volatileRule("tracks[*].key_frames", num, "frames", "已收关键帧数取决于取样时刻"),
		volatileRule("tracks[*].gop_size", num, "gop", "GOP 大小取决于取样时刻"),
		volatileRule("tracks[*].gop_interval_ms", num, "gop", "GOP 间隔取决于真实时钟"),
	)
	c.HTTP(harness.API("getMediaInfo", "schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", "video_only"), rules...)
}
