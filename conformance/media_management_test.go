package conformance

import (
	"strconv"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// mediaViewer 建立真实拉流连接，先等播放成功，避免把握手阶段当成在线读者。
func mediaViewer(t *testing.T, srv harness.Server, stream string) *w.Session {
	t.Helper()
	s, err := w.Dial(harness.ServerAddr(srv, srv.Ports().RTMP))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.Setup()
	s.SendCmd(0, w.CreateStreamCmd(2))
	s.Drain("create")
	s.SendCmd(w.MediaStream, w.PlayCmd(4, stream))
	s.Drain("play", w.Quiet(rtmpReportWait), w.StopAfter(w.IsStatus("NetStream.Play.Start")))
	if !s.Saw("NetStream.Play.Start") || s.Err() != nil || s.Closed() {
		t.Fatalf("播放未成功，关闭=%v 错误=%v", s.Closed(), s.Err())
	}
	return s
}

// mediaClosed 等到客户端收到断开，避免只验证服务端的响应码。
func mediaClosed(t *testing.T, s *w.Session) {
	t.Helper()
	s.Drain("close", w.UntilClosed(), w.MaxWait(rtmpReportWait))
	if !s.Closed() || s.Err() != nil {
		t.Fatalf("连接未及时断开，关闭=%v 错误=%v", s.Closed(), s.Err())
	}
}

// mediaViewerID 用会话表核实播放器的连接信息。地址、端口和标识由运行环境分配，只要求两份响应一致。
func mediaViewerID(t *testing.T, srv harness.Server, q []string, out map[string]any) string {
	t.Helper()
	players := shellAPI(t, srv, "getMediaPlayerList", q...)
	items, ok := players["data"].([]any)
	if players["code"] != float64(0) || !ok || len(items) != 1 {
		t.Fatalf("应有一个播放器，实际 %v", players)
	}
	viewer := items[0].(map[string]any)
	sessions := shellAPI(t, srv, "getAllSession", "local_port", strconv.Itoa(srv.Ports().RTMP))
	rows, ok := sessions["data"].([]any)
	if sessions["code"] != float64(0) || !ok || len(rows) != 2 {
		t.Fatalf("应有推拉两条连接，实际 %v", sessions)
	}
	for _, row := range rows {
		session := row.(map[string]any)
		if session["id"] != viewer["identifier"] {
			continue
		}
		for _, key := range []string{"local_ip", "local_port", "peer_ip", "peer_port", "identifier", "typeid"} {
			if viewer[key] == nil || session[key] != viewer[key] {
				t.Fatalf("播放器 %v 和会话 %v 的 %s 不一致", viewer, session, key)
			}
		}
		out["player_type"] = viewer["typeid"]
		out["session_type"] = session["type"]
		return session["id"].(string)
	}
	t.Fatalf("会话表 %v 里没有播放器 %v", sessions, viewer)
	return ""
}

// mediaOnlineFacts 比对同一条流的列表和详情，只记录与采样时刻及连接地址无关的字段。
func mediaOnlineFacts(t *testing.T, srv harness.Server, q []string, out map[string]any) {
	t.Helper()
	info := shellAPI(t, srv, "getMediaInfo", q...)
	list := shellAPI(t, srv, "getMediaList", q...)
	rows, ok := list["data"].([]any)
	if list["code"] != float64(0) || info["code"] != float64(0) || !ok || len(rows) != 1 {
		t.Fatalf("媒体列表或详情不符合预期 %v %v", list, info)
	}
	row := rows[0].(map[string]any)
	for _, key := range []string{"app", "stream", "schema", "vhost", "originType", "originTypeStr", "readerCount", "totalReaderCount", "totalBytes"} {
		if info[key] == nil || info[key] != row[key] {
			t.Fatalf("列表 %v 和详情 %v 的 %s 不一致", row, info, key)
		}
		out[key] = info[key]
	}
	for i, track := range row["tracks"].([]any) {
		item := track.(map[string]any)
		out["track"+strconv.Itoa(i)] = []any{item["codec_id_name"], item["ready"], item["frames"]}
	}
	out["online"] = shellAPI(t, srv, "isMediaOnline", q...)
	out["wrong_app"] = shellAPI(t, srv, "getMediaList", "schema", "rtmp", "app", "other", "stream", info["stream"].(string))
}

// mediaKickSessions 限定到独立服务的 RTMP 端口，验证批量踢出会真正断开连接，且重复操作不会再命中。
func mediaKickSessions(t *testing.T, srv harness.Server, out map[string]any) {
	t.Helper()
	port := strconv.Itoa(srv.Ports().RTMP)
	s, err := w.Dial(harness.ServerAddr(srv, srv.Ports().RTMP))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.Setup()
	shellWaitFor(t, "只剩新建的 RTMP 连接", func() bool {
		rows, ok := shellAPI(t, srv, "getAllSession", "local_port", port)["data"].([]any)
		return ok && len(rows) == 1
	})
	out["kick_all"] = shellAPI(t, srv, "kick_sessions", "local_port", port)
	mediaClosed(t, s)
	shellWaitFor(t, "踢出后无 RTMP 连接", func() bool {
		return shellAPI(t, srv, "getAllSession", "local_port", port)["data"] == nil
	})
	out["kick_remaining"] = shellAPI(t, srv, "kick_sessions", "local_port", port)
}

// TestMedia_lifecycle 用同一路真实推拉串起查询、踢人、关流，确保接口操作也能改变客户端看到的状态。
func TestMedia_lifecycle(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "推拉 live/manage 并踢会话、关流"})
	c.Doc("媒体管理操作与推拉连接", func(srv harness.Server) (any, error) {
		q := []string{"schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", "manage"}
		out := make(map[string]any)
		pub := rtmpPublisher(t, srv, "manage")
		for _, batch := range []string{"meta", "config", "key", "audio"} {
			rtmpBatch(t, pub, batch)
		}
		player := mediaViewer(t, srv, "manage")
		shellWaitFor(t, "读者上线", func() bool {
			return shellAPI(t, srv, "getMediaInfo", q...)["readerCount"] == float64(1)
		})
		mediaOnlineFacts(t, srv, q, out)
		id := mediaViewerID(t, srv, q, out)
		out["close_busy"] = shellAPI(t, srv, "close_stream", q...)
		out["kick"] = shellAPI(t, srv, "kick_session", "id", id)
		mediaClosed(t, player)
		shellWaitFor(t, "读者退出", func() bool {
			return shellAPI(t, srv, "getMediaInfo", q...)["readerCount"] == float64(0)
		})
		out["empty"] = shellAPI(t, srv, "getMediaPlayerList", q...)
		out["kick_again"] = shellAPI(t, srv, "kick_session", "id", id)
		player = mediaViewer(t, srv, "manage")
		mediaViewerID(t, srv, q, out)
		out["close"] = shellAPI(t, srv, "close_streams", append(q, "force", "1")...)
		mediaClosed(t, pub)
		mediaClosed(t, player)
		shellWaitFor(t, "关流后下线", func() bool {
			return shellAPI(t, srv, "isMediaOnline", q...)["online"] == false
		})
		out["offline"] = shellAPI(t, srv, "isMediaOnline", q...)
		out["close_again"] = shellAPI(t, srv, "close_streams", q...)
		mediaKickSessions(t, srv, out)
		return out, nil
	})
}
