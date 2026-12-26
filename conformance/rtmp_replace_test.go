package conformance

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// replacementName 是发布 Hook 统一指定的转协议输出名。
const replacementName = "replaced"

// replacePublish 固定首个 GOP，保证查询时原始源与派生源都已收到可播放的数据。
func replacePublish(t *testing.T, srv harness.Server, name string) *w.Session {
	t.Helper()
	s := rtmpPublisher(t, srv, name)
	rtmpBatch(t, s, "meta")
	rtmpBatch(t, s, "config")
	sendTrackBatch(t, s, 0, edgeBatchSize)
	return s
}

// replaceConflict 第二个发布者使用不同的输入名，检查同一个输出名在鉴权和实际写入阶段如何处理。
func replaceConflict(t *testing.T, srv harness.Server) []bool {
	t.Helper()
	s := rtmpPublisher(t, srv, "other")
	defer s.Close()
	return writeConflict(t, s)
}

// writeConflict 让已获得发布许可的连接发出两轨首帧，区分鉴权拒绝和媒体登记冲突。
func writeConflict(t *testing.T, s *w.Session) []bool {
	t.Helper()
	s.Send(w.Msg{Type: w.TypeData, Stream: w.MediaStream, Payload: w.SetDataFrame(w.Metadata())}, 4)
	for _, raw := range []struct {
		kind byte
		csid uint32
		data []byte
	}{
		{w.TypeVideo, 7, w.H264Config()}, {w.TypeAudio, 6, w.AACConfig()},
		{w.TypeVideo, 7, w.H264Key()}, {w.TypeAudio, 6, w.AACFrame()}, {w.TypeVideo, 7, w.H264Inter()},
	} {
		s.Send(w.Msg{Type: raw.kind, Stream: w.MediaStream, Payload: raw.data}, raw.csid)
	}
	s.Drain("登记冲突", w.Quiet(rtmpReportWait))
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	return []bool{s.Saw("NetStream.Publish.Start"), s.Closed()}
}

// replaceSources 记录实际来源地址和协议对应的流名，区分直通原包与重封装的输出。
func replaceSources(t *testing.T, srv harness.Server) map[string]any {
	t.Helper()
	r := shellAPI(t, srv, "getMediaList", "app", "live")
	rows, ok := r["data"].([]any)
	if !ok || len(rows) != 4 {
		t.Fatalf("预期四个输出 %v", r)
	}
	out := map[string]any{}
	for _, raw := range rows {
		row := raw.(map[string]any)
		out[row["schema"].(string)] = []any{row["stream"], row["originUrl"]}
	}
	return out
}

// TestRTMPReplace 先直通再热切到重封装，用同一个目标名验证冲突不会挤掉原读者，关闭后可以重用。
func TestRTMPReplace(t *testing.T) {
	h := harness.StartHookServer(t)
	h.SetHandler("/index/hook/on_publish", harness.HookHandler{Body: []byte(`{"code":0,"stream_replace":"replaced","continue_push_ms":0,"enable_hls":false}`)})
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "按回调修改转协议输出名", Start: harness.StartOptions{Hook: h, HookNames: []string{"on_publish"}}})
	c.Doc("改名、冲突、释放和重新登记", func(srv harness.Server) (any, error) {
		pub := replacePublish(t, srv, "original")
		out := []any{replaceSources(t, srv)}
		rtmpEnd(t, pub)
		waitRecordSource(t, srv, replacementName, "rtsp", false)
		rtmpApply(t, srv, "rtmp.directProxy", "0")
		main := replacePublish(t, srv, "original")
		out = append(out, replaceSources(t, srv))
		if !streamOnline(srv, replacementName) || streamOnline(srv, "original") {
			return nil, fmt.Errorf("重封装名字错误 %v", out)
		}
		viewer := mediaViewer(t, srv, replacementName)
		viewer.Drain("清空首组缓存", w.Quiet(rtmpQuiet))
		out = append(out, replaceConflict(t, srv))
		edgeMore(main, 1)
		got := edgeReceive(viewer)
		if got[0] == 0 || got[1] == 0 {
			return nil, fmt.Errorf("冲突后在播中断 %v", got)
		}
		edgeClose(t, srv, replacementName)
		mediaClosed(t, viewer)
		waitRecordSource(t, srv, replacementName, "rtsp", false)
		again := replacePublish(t, srv, "next")
		out = append(out, replaceSources(t, srv))
		rtmpEnd(t, again)
		waitRecordSource(t, srv, replacementName, "rtmp", false)
		return out, srv.Alive()
	})
}

// TestRTMPReplaceOwnership 先连接的一方最后才写，另一方先登记。两种模式都要按实际输出名判断归属。
func TestRTMPReplaceOwnership(t *testing.T) {
	for _, direct := range []string{"1", "0"} {
		t.Run(direct, func(t *testing.T) {
			h := harness.StartHookServer(t)
			h.SetHandler("/index/hook/on_publish", harness.HookHandler{Body: []byte(`{"code":0,"stream_replace":"dest","continue_push_ms":0,"enable_hls":false}`)})
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "竞争同一派生流名并重用", Start: harness.StartOptions{
				Hook: h, HookNames: []string{"on_publish"}, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtmp", "directProxy", direct)},
			}})
			c.Doc("后写入者退出，登记者可继续播放", func(srv harness.Server) (any, error) {
				name := "dest"
				if direct == "1" {
					name = "second"
				}
				first := rtmpPublisher(t, srv, "first")
				winner := replacePublish(t, srv, "second")
				before := replaceSources(t, srv)
				status := writeConflict(t, first)
				if !status[1] {
					return nil, fmt.Errorf("迟送媒体的一方未断开")
				}
				after := replaceSources(t, srv)
				edgeClose(t, srv, name)
				mediaClosed(t, winner)
				waitRecordSource(t, srv, "dest", "rtsp", false)
				playback := watchConflict(t, srv, name)
				return []any{before, status, after, playback}, srv.Alive()
			})
		})
	}
}

// watchConflict 重新发布并在已有观众时引入竞争者，五秒媒体应能连续解码，冲突流退出后只保留原来的四个源。
func watchConflict(t *testing.T, srv harness.Server, name string) map[string]any {
	t.Helper()
	harness.RequireFFmpeg(t)
	addr := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/"
	pub, err := harness.PushRTMP(t.Context(), addr+"second", mediaTracksStreams[0].spec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pub.Stop() }() // 尽力清理：提前失败也要结束推流，正常退出时另行检查错误
	waitTracksReady(t, srv, name)
	ctx, cancel := context.WithTimeout(t.Context(), flvWait+rtmpReportWait)
	defer cancel()
	var log strings.Builder
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-nostdin", "-xerror", "-threads", "1", "-analyzeduration", "500000", "-i", addr+name, "-map", "0:v:0", "-map", "0:a:0", "-t", "5", "-progress", "pipe:1", "-f", "null", "-")
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	shellWaitFor(t, "原观众已加入", func() bool {
		return shellAPI(t, srv, "getMediaInfo", edgeQuery(name)...)["readerCount"] == float64(1)
	})
	late := rtmpPublisher(t, srv, "first")
	if !writeConflict(t, late)[1] {
		t.Error("已有观众时未断开冲突推流")
	}
	rows := replaceSources(t, srv)
	if err := <-done; err != nil || progressInt(log.String(), "frame") != 75 || !strings.Contains(log.String(), "progress=end") {
		t.Fatalf("五秒解码未达 75 帧 %v %s", err, log.String())
	}
	t.Logf("%s 五秒解码 75 帧，音频和视频均已映射", name)
	if err := pub.Stop(); err != nil {
		t.Fatal(err)
	}
	waitRecordSource(t, srv, name, "rtmp", false)
	return rows
}
