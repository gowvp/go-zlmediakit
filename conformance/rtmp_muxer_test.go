package conformance

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestRTMP_muxerSources 用同一条真实推流核对直通和转协议的轨道，并检查停推后两个源一起注销。
func TestRTMP_muxerSources(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{Mutates: "发布和停止 live/muxer", Start: harness.StartOptions{
		ExtraOverlays: []harness.ConfigOverlay{{Section: "protocol", Key: "continue_push_ms", Value: "0"}},
	}})
	c.Doc("RTMP 推流的直通源和 RTSP 源", func(srv harness.Server) (any, error) {
		p, err := harness.PushRTMP(t.Context(), fmt.Sprintf("rtmp://127.0.0.1:%d/live/muxer", srv.Ports().RTMP), mediaTracksStreams[0].spec)
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() {
			if err := p.Stop(); err != nil {
				t.Logf("停止推流失败：%v", err)
			}
		})
		waitTracksReady(t, srv, "muxer")
		out := map[string]any{}
		for _, schema := range []string{"rtmp", "rtsp"} {
			out[schema] = muxerSource(t, srv, schema)
		}
		if err := p.Stop(); err != nil {
			return nil, err
		}
		for _, schema := range []string{"rtmp", "rtsp"} {
			shellWaitFor(t, schema+" 注销", func() bool {
				r := shellAPI(t, srv, "isMediaOnline", "schema", schema, "vhost", "__defaultVhost__", "app", "live", "stream", "muxer")
				return r["code"] == float64(0) && r["online"] == false
			})
		}
		return out, nil
	})
}

// muxerSource 只记录不随采样时刻变化的轨道参数和来源，帧数、码率和连接信息由推流进度与随机端口决定。
func muxerSource(t *testing.T, srv harness.Server, schema string) []any {
	t.Helper()
	r := shellAPI(t, srv, "getMediaInfo", "schema", schema, "vhost", "__defaultVhost__", "app", "live", "stream", "muxer")
	rows, ok := r["tracks"].([]any)
	if !ok || len(rows) != 2 || r["code"] != float64(0) {
		t.Fatalf("%s 未注册双轨源：%v", schema, r)
	}
	out := []any{r["originType"], r["originTypeStr"]}
	for _, row := range rows {
		tr := row.(map[string]any)
		out = append(out, []any{tr["codec_id_name"], tr["ready"], tr["width"], tr["height"], tr["sample_rate"]})
	}
	return out
}

// TestRTMP_muxerChanged 只订阅 RTSP 事件，验证同名的 RTMP 直通源不会混入，并核对注册和注销的轨道字段。
func TestRTMP_muxerChanged(t *testing.T) {
	h := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "发布和停止 live/changed", Start: harness.StartOptions{
		Hook: h, HookNames: []string{"on_stream_changed"},
		ExtraOverlays: []harness.ConfigOverlay{{Section: "hook", Key: "stream_changed_schemas", Value: "rtsp"}},
	}})
	c.Doc("RTSP 输出的注册与注销通知", func(srv harness.Server) (any, error) {
		s := rtmpPublisher(t, srv, "changed")
		for _, batch := range []string{"meta", "config", "key", "audio"} {
			rtmpBatch(t, s, batch)
		}
		const path = "/index/hook/on_stream_changed"
		if _, err := h.WaitFor(path, 1, rtmpReportWait); err != nil {
			return nil, err
		}
		rtmpEnd(t, s)
		calls, err := h.WaitFor(path, 2, rtmpReportWait)
		if err != nil {
			return nil, err
		}
		var out []any
		for _, call := range calls {
			var obj map[string]any
			if err := json.Unmarshal(call.Body, &obj); err != nil {
				return nil, err
			}
			var codecs []any
			if tracks, ok := obj["tracks"].([]any); ok {
				for _, tr := range tracks {
					codecs = append(codecs, tr.(map[string]any)["codec_id_name"])
				}
			}
			out = append(out, []any{obj["regist"], obj["schema"], obj["app"], obj["stream"], obj["originType"], codecs})
		}
		return out, nil
	})
}
