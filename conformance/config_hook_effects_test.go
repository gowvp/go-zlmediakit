package conformance

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// 两档相差 900 毫秒，给容器调度和回调往返留出 450 毫秒。
const configWaitGap = 450 * time.Millisecond

// TestConfigEffectsHooks 用四条独立的缺流请求验证回调改址、禁用和恢复，避免命中旧的播放会话。
// 每轮都等到 404 才检查回调，避免把还在等待缺流的请求误算成没有回调。
func TestConfigEffectsHooks(t *testing.T) {
	h := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{
		Name: t.Name(), NeedsLocal: true, Mutates: "热改播放和缺流回调，切换实例名和等待时间",
	})
	srv := c.Server()
	base := "http://" + originHost(t, h.Port())
	var short, long time.Duration
	for _, step := range []struct{ name, enable, wait string }{
		{"east", "1", "300"}, {"north", "1", "1200"}, {"silent", "0", "1200"}, {"west", "1", "300"},
	} {
		rtmpApply(t, srv, "hook.enable", step.enable, "hook.on_play", base+"/play/"+step.name,
			"hook.on_stream_not_found", base+"/miss/"+step.name, "general.mediaServerId", step.name,
			"general.maxStreamWaitMS", step.wait)
		before := len(h.Records())
		start := time.Now()
		resp := hlsGet(c, "/rtp/"+step.name+"/hls.m3u8")
		elapsed := time.Since(start)
		if resp.Status != http.StatusNotFound {
			t.Fatalf("%s 缺流时收到 HTTP %d", step.name, resp.Status)
		}
		if step.wait == "300" {
			short = max(short, elapsed)
		} else if long == 0 || elapsed < long {
			long = elapsed
		}
		t.Log(step.name, "缺流等待", elapsed)
		whipDoc(c, step.name, configHookCalls(t, h.Records()[before:]))
	}
	if long-short < configWaitGap {
		t.Fatalf("等待时限未拉开：短档最大 %v，长档最小 %v", short, long)
	}
}

// configHookCalls 只提取本次切换的目标和实例名，连接 ID、客户端端口随请求变化。
// 正常情况每条缺流请求有两次回调，禁用后没有回调。
func configHookCalls(t *testing.T, calls []harness.HookCall) []string {
	t.Helper()
	var result []string
	for _, call := range calls {
		var body struct{ MediaServerID string }
		if err := json.Unmarshal(call.Body, &body); err != nil {
			t.Fatal(err)
		}
		result = append(result, call.Path()+" "+body.MediaServerID)
	}
	return result
}
