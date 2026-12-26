package conformance

import (
	"fmt"
	"slices"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

const (
	// mixedHookPath 只改变下一次发布的应答，确保前一条已上线的流保留原配置。
	mixedHookPath = "/index/hook/on_publish"
	// mixedTarget 是普通推流的原名，也是其他流在回调里指定的输出名。
	mixedTarget = "dest"
)

// mixedHook 让两路推流独立指定派生协议，普通流的应答完全不带替换字段。
func mixedHook(h *harness.HookServer, name, schema string) {
	mapping := ""
	if name == "mapped" || name == "late" || name == "second" {
		mapping = `"stream_replace":"dest",`
	}
	body := fmt.Sprintf(`{"code":0,%s"continue_push_ms":0,"hls_save_path":"./www","enable_hls":%t,"enable_hls_fmp4":%t,"enable_rtsp":%t,"enable_ts":%t,"enable_fmp4":%t}`,
		mapping, schema == "hls", schema == "hls.fmp4", schema == "rtsp", schema == "ts", schema == "fmp4")
	h.SetHandler(mixedHookPath, harness.HookHandler{Body: []byte(body)})
}

// TestRTMPMixedConflict 区分准入时同名、派生时同名和实际无冲突，两个方向都要看来源是否保留。
func TestRTMPMixedConflict(t *testing.T) {
	for _, tc := range []struct {
		label, direct, first, late, schema, other, phase string
	}{
		{"rtsp", "1", "mapped", "dest", "rtsp", "rtsp", "第二批"},
		{"ts", "1", "mapped", "dest", "ts", "ts", "第二批"},
		{"fmp4", "1", "mapped", "dest", "fmp4", "fmp4", "第二批"},
		{"reverse", "1", "dest", "late", "rtsp", "rtsp", "第二批"},
		{"both", "1", "mapped", "late", "rtsp", "rtsp", "第二批"},
		{"duplicate", "1", "dest", "dest", "rtsp", "rtsp", "准入"},
		{"ordinary", "1", "dest", "other", "rtsp", "rtsp", "共存"},
		{"disjoint", "1", "mapped", "dest", "rtsp", "ts", "共存"},
		{"remux", "0", "mapped", "dest", "rtsp", "rtsp", "准入"},
		{"remuxReverse", "0", "dest", "late", "rtsp", "rtsp", "第二批"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()
			h := harness.StartHookServer(t)
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "改变输出名称与派生协议", Start: harness.StartOptions{
				Hook: h, HookNames: []string{"on_publish"}, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtmp", "directProxy", tc.direct)},
			}})
			c.Doc("同名发布的拒绝阶段与实际来源", func(srv harness.Server) (any, error) {
				mixedHook(h, tc.first, tc.schema)
				first := replacePublish(t, srv, tc.first)
				before := mixedSources(t, srv)
				mixedHook(h, tc.late, tc.other)
				phase := mixedPhase(t, srv, tc.late)
				after := mixedSources(t, srv)
				if phase != tc.phase || len(before) != 2 || (phase != "共存" && !slices.Equal(before, after)) || (phase == "共存" && len(after) != 4) {
					return nil, fmt.Errorf("实际阶段 %s，来源 %v → %v", phase, before, after)
				}
				rtmpEnd(t, first)
				waitRecordSource(t, srv, mixedTarget, tc.schema, false)
				return []any{phase, before, after, mixedSources(t, srv)}, srv.Alive()
			})
		})
	}
}

// mixedSources 按协议和实际注册名排序，每组最多四个源，避免登记顺序影响比较。
func mixedSources(t *testing.T, srv harness.Server) []string {
	t.Helper()
	result := shellAPI(t, srv, "getMediaList", "app", "live")
	if result["code"] != float64(0) {
		t.Fatal(result)
	}
	var out []string
	if result["data"] != nil {
		for _, raw := range result["data"].([]any) {
			row := raw.(map[string]any)
			out = append(out, row["schema"].(string)+"/"+row["stream"].(string))
		}
	}
	slices.Sort(out)
	return out
}

// mixedPhase 按配置和关键帧、第二个视频加音频两批发包，分清提前拒绝和登记派生源时断开。
func mixedPhase(t *testing.T, srv harness.Server, name string) string {
	t.Helper()
	s, err := w.Dial(harness.ServerAddr(srv, srv.Ports().RTMP))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.Setup()
	s.SendCmd(0, w.CreateStreamCmd(2))
	s.Drain("create")
	s.SendCmd(w.MediaStream, w.PublishCmd(3, name, "live"))
	s.Drain("publish", w.Quiet(rtmpReportWait), w.StopAfter(w.IsAnyStatus))
	if !s.Saw("NetStream.Publish.Start") {
		s.Drain("拒绝", w.UntilClosed(), w.MaxWait(rtmpReportWait))
		if !s.Saw("NetStream.Publish.BadName") || !s.Closed() || s.Err() != nil {
			t.Fatalf("未收到拒绝 %v", s.Err())
		}
		return "准入"
	}
	s.Send(w.Msg{Type: w.TypeData, Stream: w.MediaStream, Payload: w.SetDataFrame(w.Metadata())}, 4)
	s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Payload: w.H264Config()}, 7)
	s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Payload: w.AACConfig()}, 6)
	sendTrackBatch(t, s, 0, 1)
	s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Timestamp: edgeStepMS, Payload: w.H264Inter()}, 7)
	s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Timestamp: edgeStepMS, Payload: w.AACFrame()}, 6)
	s.Drain("第二批", w.Quiet(2*rtmpQuiet))
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	if s.Closed() {
		return "第二批"
	}
	sendTrackBatch(t, s, 2, edgeBatchSize)
	return "共存"
}

// TestRTMPMixedHLS 让两种切片分别成为唯一冲突点，验证普通地址不能播出输家的视频且原流持续可播。
func TestRTMPMixedHLS(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, schema := range []string{"hls", "hls.fmp4"} {
		t.Run(schema, func(t *testing.T) {
			t.Parallel()
			h := harness.StartHookServer(t)
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "普通发布与改名后的切片同名", Start: harness.StartOptions{
				Hook: h, HookNames: []string{"on_publish"}, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("general", "maxStreamWaitMS", "1000")},
			}})
			c.Doc("切片持续播放，冲突的普通流注销", func(srv harness.Server) (any, error) {
				mixedHook(h, "second", schema)
				first := conflictPublisher(t, srv, "second", 320)
				before := waitConflictHLS(t, srv, schema, "second", 320)
				mixedHook(h, mixedTarget, schema)
				waitConflictExit(t, conflictPublisher(t, srv, mixedTarget, 160))
				after := conflictRecovery(t, srv, schema)
				flv, err := hlsFetch(srv, "/live/dest.live.flv", nil)
				if err != nil || flv.status != 404 {
					return nil, fmt.Errorf("竞争者 FLV 地址返回 %d %v", flv.status, err)
				}
				if err := first.Stop(); err != nil {
					return nil, err
				}
				waitRecordSource(t, srv, mixedTarget, schema, false)
				mixedHook(h, "late", schema)
				next := conflictPublisher(t, srv, "late", 160)
				reused := waitConflictHLS(t, srv, schema, "late", 160)
				if err := next.Stop(); err != nil {
					return nil, err
				}
				waitRecordSource(t, srv, mixedTarget, schema, false)
				return []any{before, after, flv.status, reused}, srv.Alive()
			})
		})
	}
}
