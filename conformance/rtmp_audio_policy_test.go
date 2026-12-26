package conformance

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// sendTrackBatch 分两批交替推 H264 和 AAC，复现首个关键帧没有音频、第二帧起才有音频的真实输入。
func sendTrackBatch(t *testing.T, s *w.Session, begin, end int) {
	t.Helper()
	// 最多一个测试批次，共 20 帧，每五帧一个关键帧。
	for i := begin; i < end; i++ {
		frame := w.H264Inter()
		if i%5 == 0 {
			frame = w.H264Key()
		}
		stamp := uint32(i * edgeStepMS)
		s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Timestamp: stamp, Payload: frame}, 7)
		if i > 0 {
			s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Timestamp: stamp, Payload: w.AACFrame()}, 6)
		}
	}
	s.Drain("已发送", w.Quiet(rtmpQuiet))
	if s.Closed() || s.Err() != nil {
		t.Fatalf("推送失败，关闭 %v，错误 %v", s.Closed(), s.Err())
	}
}

// trackCounts 对照详情和列表的计数，保留轨道顺序与总字节，避免只验一种接口。
func trackCounts(t *testing.T, srv harness.Server, name string) []any {
	t.Helper()
	q := edgeQuery(name)
	info := shellAPI(t, srv, "getMediaInfo", q...)
	list := shellAPI(t, srv, "getMediaList", q...)
	items, ok := list["data"].([]any)
	if !ok || len(items) != 1 || info["code"] != float64(0) {
		t.Fatalf("未登记 %s: %v %v", name, info, list)
	}
	var out []any
	for _, r := range []map[string]any{info, items[0].(map[string]any)} {
		out = append(out, r["totalBytes"])
		for _, row := range r["tracks"].([]any) {
			tr := row.(map[string]any)
			out = append(out, []any{tr["codec_id_name"], tr["frames"]})
		}
	}
	return out
}

// TestRTMPAudioPolicy 核对配置和单流覆盖，重点区分直通原包、重新封装以及 API 实际登记的音轨。
func TestRTMPAudioPolicy(t *testing.T) {
	h := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "修改音频配置和发布回调并重推", Start: harness.StartOptions{Hook: h, HookNames: []string{"on_publish"}}})
	c.Doc("禁用音频时的直通与重封装", func(srv harness.Server) (any, error) {
		out := map[string]any{}
		for _, spec := range []struct{ name, direct, audio, reply string }{
			{"normal", "1", "1", `{"code":0}`},
			{"direct", "1", "0", `{"code":0}`},
			{"remux", "0", "0", `{"code":0}`},
			{"hookremux", "0", "1", `{"code":0,"enable_audio":false}`},
			{"hookdirect", "1", "1", `{"code":0,"enable_audio":false}`},
			{"restore", "0", "1", `{"code":0}`},
		} {
			rtmpApply(t, srv, "rtmp.directProxy", spec.direct, "protocol.enable_audio", spec.audio)
			h.SetHandler("/index/hook/on_publish", harness.HookHandler{Body: []byte(spec.reply)})
			s := rtmpPublisher(t, srv, spec.name)
			rtmpBatch(t, s, "meta")
			rtmpBatch(t, s, "config")
			sendTrackBatch(t, s, 0, 2)
			start := trackCounts(t, srv, spec.name)
			sendTrackBatch(t, s, 2, edgeBatchSize)
			out[spec.name] = []any{start, trackCounts(t, srv, spec.name), playbackTracks(t, srv, spec.name)}
			rtmpEnd(t, s)
		}
		return out, srv.Alive()
	})
}

// playbackTracks 从真实播放连接检查元数据和音视频包，避免只看到 API 已隐藏的轨道。
func playbackTracks(t *testing.T, srv harness.Server, name string) map[string]any {
	t.Helper()
	out := map[string]any{}
	for _, raw := range edgeFirstPackets(t, srv, false, name) {
		m := raw.(map[string]any)
		switch m["type"].(uint8) {
		case w.TypeData:
			out["meta"] = m["amf"]
		case w.TypeAudio:
			out["audio"] = true
		case w.TypeVideo:
			out["video"] = true
		}
	}
	if out["video"] != true {
		t.Fatalf("%s 没有视频: %v", name, out)
	}
	return out
}

// TestRTMPChangedFields 逐个比较不同线程数下的注册和注销通知，保留所有轨道字段及丢包率。
func TestRTMPChangedFields(t *testing.T) {
	for _, n := range []int{1, harness.ConformanceThreadCount} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			h := harness.StartHookServer(t)
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "发布双轨并检查注册和注销通知", Start: harness.StartOptions{
				Threads: n, Hook: h, HookNames: []string{"on_stream_changed"},
				ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("hook", "stream_changed_schemas", "rtmp")},
			}})
			c.Doc("直通源完整回调", func(srv harness.Server) (any, error) {
				s := rtmpPublisher(t, srv, "fields")
				for _, k := range []string{"meta", "config", "key"} {
					rtmpBatch(t, s, k)
				}
				if _, err := h.WaitFor(whipChanged, 1, rtmpReportWait); err != nil {
					return nil, err
				}
				first := shellAPI(t, srv, "getMediaInfo", edgeQuery("fields")...)["tracks"]
				normalizeGOP(first)
				rtmpBatch(t, s, "audio")
				rtmpEnd(t, s)
				calls, err := h.WaitFor(whipChanged, 2, rtmpReportWait)
				if err != nil {
					return nil, err
				}
				out := []any{first}
				for _, call := range calls {
					var ev map[string]any
					if err := json.Unmarshal(call.Body, &ev); err != nil {
						return nil, err
					}
					if ev["regist"] == true {
						normalizeRegistration(t, ev, srv.Ports().RTMP)
					}
					out = append(out, ev)
				}
				return out, nil
			})
		})
	}
}

// normalizeGOP 首个 GOP 的计时从收到配置开始，各平台调度有毫秒差异，保留非负校验和字段存在性。
func normalizeGOP(tracks any) {
	for _, r := range tracks.([]any) {
		tr := r.(map[string]any)
		if interval, ok := tr["gop_interval_ms"].(float64); ok && interval >= 0 {
			tr["gop_interval_ms"] = "elapsed"
		}
	}
}

// normalizeRegistration 校验随机端口和连接标识后统一命名，容器与宿主的回环地址不同。
func normalizeRegistration(t *testing.T, ev map[string]any, port int) {
	t.Helper()
	socket := ev["originSock"].(map[string]any)
	if socket["local_port"] != float64(port) || socket["peer_port"].(float64) <= 0 || !strings.Contains(socket["identifier"].(string), "-") {
		t.Fatalf("连接标识异常 %v", socket)
	}
	for _, k := range []string{"local_ip", "peer_ip"} {
		if net.ParseIP(socket[k].(string)) == nil {
			t.Fatalf("地址异常 %v", socket)
		}
		socket[k] = "ip"
	}
	socket["local_port"], socket["peer_port"], socket["identifier"] = "rtmp", "client", "session"
	// createStamp 是进程运行时的 Unix 秒数，不能直接写进金样。
	if ev["createStamp"].(float64) > 0 {
		ev["createStamp"] = "unix"
	}
	normalizeGOP(ev["tracks"])
}
