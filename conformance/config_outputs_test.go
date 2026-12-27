package conformance

import (
	"slices"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestConfigEffectsOutputs 给不同协议交错设值，防止用同一组开关控制所有输出也能过测试。
// 用例只检查媒体注册和注销，能否正常播放还要看各协议的解码用例。
func TestConfigEffectsOutputs(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{
		Name: t.Name(), NeedsLocal: true, Mutates: "切换协议输出，发布三路双轨流，再逐一注销",
		Start: harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
			hlsOverlay("protocol", "continue_push_ms", "0"), hlsOverlay("protocol", "enable_hls", "0"),
		}},
	})
	srv := c.Server()
	// 三路并存，每轮重查之前发布的流，确认切换不会修改存量流。
	var streams []string
	for _, row := range []struct{ stream, rtsp, ts, fmp4 string }{
		{"first", "1", "0", "1"}, {"second", "0", "1", "1"}, {"third", "1", "1", "0"},
	} {
		rtmpApply(t, srv, "protocol.enable_rtsp", row.rtsp, "protocol.enable_ts", row.ts, "protocol.enable_fmp4", row.fmp4)
		pub := rtmpPublisher(t, srv, row.stream)
		for _, batch := range []string{"meta", "config", "key", "audio"} {
			rtmpBatch(t, pub, batch)
		}
		defer func() {
			if !t.Failed() {
				rtmpEnd(t, pub)
				shellWaitFor(t, row.stream+" 注销", func() bool { return len(configSchemas(t, srv, row.stream)) == 0 })
			}
		}()
		shellWaitFor(t, row.stream+" 登记三种协议", func() bool { return len(configSchemas(t, srv, row.stream)) == 3 })
		streams = append(streams, row.stream)
		for _, name := range streams {
			whipDoc(c, row.stream+"-"+name, configSchemas(t, srv, name))
		}
	}
}

// configSchemas 只取指定流的实际注册协议。最多四个输出，排序去掉异步注册带来的顺序差异。
func configSchemas(t *testing.T, srv harness.Server, stream string) []string {
	t.Helper()
	resp := shellAPI(t, srv, "getMediaList", "app", "live", "stream", stream)
	if resp["code"] != float64(0) {
		t.Fatal(resp)
	}
	if resp["data"] == nil {
		return nil
	}
	var names []string
	for _, item := range resp["data"].([]any) {
		names = append(names, item.(map[string]any)["schema"].(string))
	}
	slices.Sort(names)
	return names
}
