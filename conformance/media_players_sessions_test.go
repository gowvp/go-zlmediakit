package conformance

import (
	"net"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// playersSessionKeys 是观看者和会话列表里都要一致的连接字段。
var playersSessionKeys = []string{"local_ip", "local_port", "peer_ip", "peer_port", "identifier", "typeid"}

// playersRow 取 getMediaPlayerList 里某个协议下某路流的全部观看者原始记录。
func playersRow(t *testing.T, srv harness.Server, schema, app, stream, vhost string) []map[string]any {
	t.Helper()
	res := shellAPI(t, srv, "getMediaPlayerList", "schema", schema, "vhost", vhost, "app", app, "stream", stream)
	var rows []map[string]any
	list, _ := res["data"].([]any)
	for _, raw := range list {
		rows = append(rows, raw.(map[string]any))
	}
	return rows
}

// playersSessions 把 getAllSession 的记录按会话 id 建表。
func playersSessions(t *testing.T, srv harness.Server) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	list, _ := shellAPI(t, srv, "getAllSession")["data"].([]any)
	for _, raw := range list {
		row := raw.(map[string]any)
		out[row["id"].(string)] = row
	}
	return out
}

// playersCheckSession 核对一条观看者记录和它在 getAllSession 里的会话：同一个 id 必须存在，六个连接字段逐项相同，
// 地址不能是空值或零端口；Go 版直连测试端，还要求对端端口就是客户端的本地端口（官方版在容器里经端口映射，不比这一项）。
func playersCheckSession(t *testing.T, srv harness.Server, row map[string]any, sessions map[string]map[string]any, v *playerViewer) {
	t.Helper()
	id, _ := row["identifier"].(string)
	session, ok := sessions[id]
	if !ok {
		t.Fatalf("观看者 %v 在 getAllSession 里没有对应会话", row)
	}
	for _, key := range playersSessionKeys {
		if row[key] != session[key] {
			t.Fatalf("观看者 %v 与会话 %v 的 %s 不一致", row, session, key)
		}
	}
	for _, key := range []string{"local_port", "peer_port"} {
		if port, _ := row[key].(float64); port <= 0 {
			t.Fatalf("观看者 %v 的 %s 不合法", row, key)
		}
	}
	for _, key := range []string{"local_ip", "peer_ip"} {
		if ip := net.ParseIP(row[key].(string)); ip == nil {
			t.Fatalf("观看者 %v 的 %s 不是合法地址", row, key)
		}
	}
	if srv.Target() == harness.TargetGo && v.client != "" {
		_, port, err := net.SplitHostPort(v.client)
		if err != nil {
			t.Fatal(err)
		}
		if got := strconv.Itoa(int(row["peer_port"].(float64))); got != port {
			t.Fatalf("%s 的对端端口应是客户端端口 %s，实际 %s", v.name, port, got)
		}
	}
}

// playersFind 按 typeid 和协议在观看者里找出这一路连接对应的记录：同一协议下 typeid 互不相同，所以能一一对上。
func playersFind(t *testing.T, srv harness.Server, v *playerViewer, typeid string) map[string]any {
	t.Helper()
	for _, row := range playersRow(t, srv, v.schema, "rtp", playersStream, "__defaultVhost__") {
		if row["typeid"] == typeid {
			return row
		}
	}
	t.Fatalf("%s 下没有 typeid=%s 的观看者", v.schema, typeid)
	return nil
}

// playersWaitGone 轮询到指定会话 id 都不在 getAllSession 里，返回是否全部回收。
func playersWaitGone(t *testing.T, srv harness.Server, ids []string) bool {
	t.Helper()
	deadline := time.Now().Add(playersTimeout)
	for {
		sessions := playersSessions(t, srv)
		left := 0
		for _, id := range ids {
			if _, ok := sessions[id]; ok {
				left++
			}
		}
		if left == 0 {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(playersPollInterval) // 轮询间隔，不是等结果：回收由会话列表判断，上面有总时限
	}
}

// playersIdleStream 建立没有观众的同应用另一路流，playersSnapshot 靠它确认观众不会串到别的流。
func playersIdleStream(t *testing.T, c *harness.Case) {
	t.Helper()
	port := rtpOpen(c, "port", "0", "stream_id", playersOther)
	rtpSend(t, rtpUDPConn(t, port), rtpPackets(t, 0x1919), false)
	hlsWaitOnline(t, c, "rtsp", playersOther, true)
}

// playersLive 在 live 应用下用同名流 rtc18 推一路 RTMP，并让一个 HTTP-FLV 观众挂上去，用来确认同名跨应用互不串。
func playersLive(t *testing.T, srv harness.Server) *playerViewer {
	t.Helper()
	s := rtmpPublisher(t, srv, playersStream)
	for _, batch := range []string{"meta", "config", "key", "audio"} {
		rtmpBatch(t, s, batch)
	}
	shellWaitFor(t, "live 应用下的同名流上线", func() bool {
		res := shellAPI(t, srv, "isMediaOnline", "schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", playersStream)
		online, _ := res["online"].(bool)
		return online
	})
	return playersHTTPApp(t, srv, "live-flv", "rtmp", "live", ".live.flv")
}

// TestMediaPlayerListSessions 五路观众同时在线时，getMediaPlayerList 的每一条都能在 getAllSession 里按 identifier 找到同一个会话，
// 连接字段逐项相同；再逐个用 kick_session 踢出，被踢的观众从列表和会话表里消失，其余观众不受影响；
// 同名不同应用的观众互不串，另一个虚拟主机查不到；最后整路关闭后所有观众的会话都被回收。
func TestMediaPlayerListSessions(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0"))
	c.Doc("观看者与会话一致、按 id 踢出", func(srv harness.Server) (any, error) {
		rtcPublisher(t, c)
		playersIdleStream(t, c)
		other := playersLive(t, srv)
		viewers := []*playerViewer{
			playersRTSP(t, srv), playersWebRTC(t, c),
			playersHTTP(t, srv, "http-ts", "ts", ".live.ts"), playersHTTP(t, srv, "http-fmp4", "fmp4", ".live.mp4"), playersHTTP(t, srv, "http-flv", "rtmp", ".live.flv"),
		}
		typeids := []string{"mediakit::RtspSession", "mediakit::WebRtcSession", "mediakit::HttpSession", "mediakit::HttpSession", "mediakit::HttpSession"}
		out := map[string]any{"online": playersSnapshot(t, srv, viewers)}
		sessions := playersSessions(t, srv)
		ids := make([]string, len(viewers))
		for i, v := range viewers {
			row := playersFind(t, srv, v, typeids[i])
			playersCheckSession(t, srv, row, sessions, v)
			ids[i] = row["identifier"].(string)
		}
		out["other_app"] = playersRowTypes(playersRow(t, srv, "rtmp", "live", playersStream, "__defaultVhost__"))
		// 官方版没开 enable_vhost 时把任何虚拟主机都归到默认虚拟主机，所以换一个名字查到的观众和默认的相同；这里只比类型，地址端口每次都不同。
		out["other_vhost"] = playersRowTypes(playersRow(t, srv, "rtsp", "rtp", playersStream, "other.vhost"))
		kicked := map[string]any{}
		for i, v := range viewers {
			kicked[v.name] = shellAPI(t, srv, "kick_session", "id", ids[i])
			viewers[i] = nil
			remain := compactViewers(viewers)
			kicked["after_"+v.name] = playersSnapshot(t, srv, remain)
			kicked["gone_"+v.name] = playersWaitGone(t, srv, ids[i:i+1])
		}
		out["kick"] = kicked
		out["other_app_after_kick"] = playersRowTypes(playersRow(t, srv, "rtmp", "live", playersStream, "__defaultVhost__"))
		out["kick_again"] = shellAPI(t, srv, "kick_session", "id", ids[0])
		other.stop()
		return out, nil
	})
}

// compactViewers 去掉已被踢掉（置空）的观众。
func compactViewers(viewers []*playerViewer) []*playerViewer {
	var out []*playerViewer
	for _, v := range viewers {
		if v != nil {
			out = append(out, v)
		}
	}
	return out
}

// playersRowTypes 把观看者记录压成排序后的 typeid 列表，用来比较不关心具体地址的情形。
func playersRowTypes(rows []map[string]any) []string {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row["typeid"].(string))
	}
	slices.Sort(out)
	return out
}

// TestMediaPlayerListReclaim 观众在线时整路关闭流：这路流下所有观众的会话都被回收，
// 同名不同应用的流和观众不受影响，流重新上线后观众列表是干净的，不带旧连接。
func TestMediaPlayerListReclaim(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0"))
	c.Doc("整路关闭后回收观众会话", func(srv harness.Server) (any, error) {
		rtcPublisher(t, c)
		playersIdleStream(t, c)
		other := playersLive(t, srv)
		viewers := []*playerViewer{
			playersRTSP(t, srv), playersWebRTC(t, c),
			playersHTTP(t, srv, "http-ts", "ts", ".live.ts"), playersHTTP(t, srv, "http-flv", "rtmp", ".live.flv"),
		}
		out := map[string]any{"online": playersSnapshot(t, srv, viewers)}
		var ids []string
		for _, schema := range []string{"rtsp", "ts", "rtmp"} {
			for _, row := range playersRow(t, srv, schema, "rtp", playersStream, "__defaultVhost__") {
				ids = append(ids, row["identifier"].(string))
			}
		}
		out["close"] = shellAPI(t, srv, "close_streams", "app", "rtp", "stream", playersStream, "force", "1")
		out["reclaimed"] = playersWaitGone(t, srv, ids)
		out["list_after_close"] = shellAPI(t, srv, "getMediaPlayerList", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "rtp", "stream", playersStream)
		out["other_app_after_close"] = playersRowTypes(playersRow(t, srv, "rtmp", "live", playersStream, "__defaultVhost__"))
		rtcPublisher(t, c)
		out["republished"] = playersSnapshot(t, srv, nil)
		other.stop()
		return out, nil
	})
}
