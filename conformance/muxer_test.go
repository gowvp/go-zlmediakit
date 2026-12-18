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
	// muxerNoneReaderDelayMS 是用例里把 general.streamNoneReaderDelayMS 调小到的值，省得每个用例等 20 秒。
	muxerNoneReaderDelayMS = "3000"
	// muxerGoneTimeout 是等流被自动关闭的最长时间。
	muxerGoneTimeout = 60 * time.Second
	// muxerHookWait 是等无人观看 Hook 的最长时间。
	muxerHookWait = 60 * time.Second
	// muxerNoneReaderHook 是无人观看事件的 Hook 路径。
	muxerNoneReaderHook = "/index/hook/on_stream_none_reader"
)

// muxerNoneReaderOptions 返回用例的启动选项：调小无人观看延迟，设置 protocol.auto_close，只开无人观看 Hook。
func muxerNoneReaderOptions(autoClose string) harness.CaseOptions {
	return harness.CaseOptions{
		Mutates: "推流 live/none_reader",
		Start: harness.StartOptions{
			HookNames: []string{"on_stream_none_reader"},
			ExtraOverlays: []harness.ConfigOverlay{
				{Section: "general", Key: "streamNoneReaderDelayMS", Value: muxerNoneReaderDelayMS},
				{Section: "protocol", Key: "auto_close", Value: autoClose},
			},
		},
	}
}

// streamOnline 请求一次 getMediaInfo（不记入金样），返回流是否还在。
func streamOnline(srv harness.Server, stream string) bool {
	q := url.Values{"secret": {srv.Secret()}, "schema": {"rtmp"}, "vhost": {"__defaultVhost__"}, "app": {"live"}, "stream": {stream}}
	resp, err := http.Get(srv.HTTPBaseURL() + "/index/api/getMediaInfo?" + q.Encode())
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
		Code int `json:"code"`
	}
	return json.Unmarshal(body, &r) == nil && r.Code == 0
}

// pushNoneReader 推一路带音视频的 RTMP 流并等轨道就绪，返回服务对象。
func pushNoneReader(t *testing.T, c *harness.Case) harness.Server {
	t.Helper()
	srv := c.Server()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p, err := harness.PushRTMP(ctx, fmt.Sprintf("rtmp://127.0.0.1:%d/live/none_reader", srv.Ports().RTMP),
		harness.StreamSpec{Video: "h264", Audio: "aac", Width: 320, Height: 240, FPS: 15, SampleRate: 44100})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Stop(); err != nil {
			t.Logf("停止推流进程: %v", err)
		}
	})
	waitTracksReady(t, srv, "none_reader")
	return srv
}

// noneReaderHookRules 是无人观看 Hook 请求里随环境变化的字段规则。
func noneReaderHookRules() []harness.Rule {
	return []harness.Rule{
		{In: harness.InHeader("Host"), Equals: "{{hook.host}}", Reason: "容器访问宿主 Hook 的主机名与端口"},
		{In: harness.InBody, Path: "mediaServerId", Equals: "{{mediaServerId}}", Reason: "mediaServerId 与配置一致"},
	}
}

// TestMuxer_noneReaderEvent 直播无人观看超过 general.streamNoneReaderDelayMS 后触发一次 on_stream_none_reader，
// auto_close 为 0 时流继续存在。
func TestMuxer_noneReaderEvent(t *testing.T) {
	harness.PendingGo(t, "ZLM-44", "RTMP 推流、on_stream_none_reader Hook 和 Muxer 接上后删除本行")
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, muxerNoneReaderOptions("0"))
	srv := pushNoneReader(t, c)
	c.HookWait(muxerNoneReaderHook, 1, muxerHookWait, noneReaderHookRules()...)
	if !streamOnline(srv, "none_reader") {
		t.Fatal("auto_close=0 时无人观看事件之后流应该还在")
	}
}

// TestMuxer_autoClose protocol.auto_close 为 1 时，无人观看超过延迟后流被直接关闭，同时仍触发无人观看事件。
func TestMuxer_autoClose(t *testing.T) {
	harness.PendingGo(t, "ZLM-44", "RTMP 推流、on_stream_none_reader Hook 和 Muxer 接上后删除本行")
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, muxerNoneReaderOptions("1"))
	srv := pushNoneReader(t, c)
	c.HookWait(muxerNoneReaderHook, 1, muxerHookWait, noneReaderHookRules()...)
	deadline := time.Now().Add(muxerGoneTimeout)
	for streamOnline(srv, "none_reader") {
		if time.Now().After(deadline) {
			t.Fatalf("auto_close=1 时流应在 %v 内被关闭", muxerGoneTimeout)
		}
		time.Sleep(200 * time.Millisecond) // 轮询间隔，不是等结果：是否关闭由 getMediaInfo 判断，上面有总超时
	}
}
