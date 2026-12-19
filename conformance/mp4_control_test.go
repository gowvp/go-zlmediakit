package conformance

import (
	"fmt"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestMP4VODOptions 先同时播放多个两秒文件，等最后启动的原速对照流结束，再检查二倍速各路是否仍在循环。
// 通过实际注销事件判断，避免固定等待和只看加载返回码掩盖参数未生效。
func TestMP4VODOptions(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestMP4VODOptions", NeedsLocal: true, Mutates: "对照多路循环和非循环点播"})
	c.Doc("循环选项及参数转换", func(srv harness.Server) (any, error) {
		vodFixture(t, srv)
		out := map[string]any{}
		for _, v := range []string{"1", "2", "true", "abc", "", "control"} {
			repeat, speed := v, "2"
			if v == "control" {
				repeat, speed = "0", "abc"
			}
			name := "repeat" + v
			m := shellAPI(t, srv, "loadMP4File", "vhost", "__defaultVhost__", "app", "live", "stream", name, "file_path", vodDir+"clip.mp4", "enable_hls", "0", "speed", speed, "file_repeat", repeat, "seek_ms", repeat)
			if m["code"] != float64(0) {
				return nil, fmt.Errorf("加载 %s: %v", name, m)
			}
			shellWaitFor(t, name+" 登记", func() bool { return streamOnline(srv, name) })
			out[name] = m
		}
		shellWaitFor(t, "原速对照流结束", func() bool { return !streamOnline(srv, "repeatcontrol") })
		for name := range out {
			out[name] = shellAPI(t, srv, "isMediaOnline", "vhost", "__defaultVhost__", "app", "live", "stream", name, "schema", "rtmp")
		}
		return out, nil
	})
}
