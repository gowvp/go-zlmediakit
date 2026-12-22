package conformance

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	pion "github.com/pion/webrtc/v4"
)

const (
	// playersStream 是 rtcPublisher 创建的 RTP 源，登记了 rtsp、rtmp、ts、fmp4 等输出。
	playersStream = "rtc18"
	// playersOther 是同名应用下另一路没有观众的流，用来确认观看者不会串到别的流。
	playersOther = "rtc19"
	// playersTimeout 是等观看者出现或消失的总时限。
	playersTimeout = 10 * time.Second
	// playersPollInterval 是轮询接口的间隔，是否到位由接口内容判断。
	playersPollInterval = 100 * time.Millisecond
	// playersHTTPTimeout 是等 HTTP 响应头的最长时间。
	playersHTTPTimeout = 5 * time.Second
)

// playersSchemas 是逐个核对观看者列表的输出协议。
var playersSchemas = []string{"rtsp", "rtmp", "ts", "fmp4"}

// playerViewer 是测试自己建立的一路观看连接，schema 是官方版会把它列在哪个协议下。
type playerViewer struct {
	name   string
	schema string
	stop   func()
	// client 是这路连接在测试端的本地地址（只有 TCP 连接才有），用来核对服务端看到的对端端口。
	client string
}

// playersHTTP 建立一路 rtp 应用下的 HTTP 长连接播放（TS、fMP4 或 FLV），读到 200 响应头才算观看成功，之后后台读取直到关闭。
func playersHTTP(t *testing.T, srv harness.Server, name, schema, suffix string) *playerViewer {
	t.Helper()
	return playersHTTPApp(t, srv, name, schema, "rtp", suffix)
}

// playersHTTPApp 同 playersHTTP，应用名由调用方指定，用来在同名流的不同应用下各挂观众。
func playersHTTPApp(t *testing.T, srv harness.Server, name, schema, app, suffix string) *playerViewer {
	t.Helper()
	conn, err := net.DialTimeout("tcp", harness.ServerAddr(srv, srv.Ports().HTTP), playersHTTPTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() }) // 尽力清理：用例结束时释放连接
	if _, err := fmt.Fprintf(conn, "GET /%s/%s%s HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n", app, playersStream, suffix); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(playersHTTPTimeout)); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%s 播放失败 %v %v", name, err, resp)
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := r.Read(buf); err != nil {
				return
			}
		}
	}()
	return &playerViewer{name: name, schema: schema, stop: func() { _ = conn.Close() }, client: conn.LocalAddr().String()} // 尽力清理：关闭即退出观看
}

// playersRTSP 用 TCP 交织完成 DESCRIBE、SETUP、PLAY，收到 PLAY 的 200 才算观看成功。
func playersRTSP(t *testing.T, srv harness.Server) *playerViewer {
	t.Helper()
	c, err := rtspwire.Dial(harness.ServerAddr(srv, srv.Ports().RTSP))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() }) // 尽力清理：用例结束时释放连接
	url := "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/rtp/" + playersStream
	id, control := "", ""
	for i, method := range []string{"DESCRIBE", "SETUP", "PLAY"} {
		u := url
		var h [][2]string
		if id != "" {
			h = append(h, [2]string{"Session", id})
		}
		if method == "SETUP" {
			u = control
			h = append(h, [2]string{"Transport", "RTP/AVP/TCP;unicast;interleaved=0-1"})
		}
		if err := c.Write(rtspwire.Request(method, u, i+1, h, "")); err != nil {
			t.Fatal(err)
		}
		r, err := c.ReadResponse(playersHTTPTimeout)
		if err != nil || r.Status != 200 {
			t.Fatalf("RTSP %s 失败 %v %+v", method, err, r)
		}
		if v, ok := r.Header("Session"); ok {
			id = splitSession(v)
		}
		if method == "DESCRIBE" {
			control = playersControl(r.Body, url)
		}
	}
	return &playerViewer{name: "rtsp", schema: "rtsp", stop: func() { _ = c.Close() }} // 尽力清理：关闭即退出观看
}

// playersControl 从 SDP 里取第一条媒体级 control 地址，相对地址接在流地址后面。
func playersControl(sdp, url string) string {
	for _, line := range strings.Split(sdp, "\n") {
		v, ok := strings.CutPrefix(strings.TrimSpace(line), "a=control:")
		if !ok || v == "*" {
			continue
		}
		if strings.Contains(v, "://") {
			return v
		}
		return url + "/" + v
	}
	return url
}

// splitSession 取 Session 头分号之前的会话号。
func splitSession(v string) string {
	id, _, _ := strings.Cut(v, ";")
	return id
}

// playersWebRTC 用真实 pion 客户端播放，ICE 和 DTLS 连通后服务端才开始发送，也才把它算作观看者。
func playersWebRTC(t *testing.T, c *harness.Case) *playerViewer {
	t.Helper()
	pc, offer := rtcPeer(t, pion.MimeTypeH264, "")
	got := make(chan struct{}, 1)
	pc.OnConnectionStateChange(func(s pion.PeerConnectionState) {
		if s == pion.PeerConnectionStateConnected {
			select {
			case got <- struct{}{}:
			default:
			}
		}
	})
	ans, err := rtcOffer(c.Server(), offer)
	if err != nil {
		t.Fatal(err)
	}
	sdp, ok := ans["sdp"].(string)
	if !ok {
		t.Fatal(ans)
	}
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: sdp}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-got:
	case <-time.After(playersTimeout):
		t.Fatal("WebRTC 播放没有连通")
	}
	return &playerViewer{name: "webrtc", schema: "rtsp", stop: func() { _ = pc.Close() }} // 尽力清理：关闭即退出观看
}

// playersList 读取某个协议下某路流的观看者，返回 typeid 排序后的列表；同时核对每一项的连接字段都在、标识互不相同。
func playersList(t *testing.T, srv harness.Server, schema, stream string) []string {
	t.Helper()
	res := shellAPI(t, srv, "getMediaPlayerList", "schema", schema, "vhost", "__defaultVhost__", "app", "rtp", "stream", stream)
	if res["code"] != float64(0) {
		t.Fatalf("getMediaPlayerList %s/%s 失败 %v", schema, stream, res)
	}
	rows, ok := res["data"].([]any)
	if !ok {
		t.Fatalf("data 应是数组 %v", res)
	}
	var types []string
	ids := map[string]bool{}
	for _, row := range rows {
		item := row.(map[string]any)
		for _, key := range []string{"local_ip", "local_port", "peer_ip", "peer_port", "identifier", "typeid"} {
			if item[key] == nil || item[key] == "" {
				t.Fatalf("%s 的观看者缺少 %s：%v", schema, key, item)
			}
		}
		id := item["identifier"].(string)
		if ids[id] {
			t.Fatalf("%s 的观看者标识重复 %s", schema, id)
		}
		ids[id] = true
		types = append(types, item["typeid"].(string))
	}
	slices.Sort(types)
	return types
}

// playersSnapshot 等到各协议的观看者数量都符合 viewers，再返回每个协议的 typeid 列表，并确认别的流没有串进观看者。
func playersSnapshot(t *testing.T, srv harness.Server, viewers []*playerViewer) map[string]any {
	t.Helper()
	want := map[string]int{}
	for _, v := range viewers {
		want[v.schema]++
	}
	out := map[string]any{}
	for _, schema := range playersSchemas {
		deadline := time.Now().Add(playersTimeout)
		for {
			got := playersList(t, srv, schema, playersStream)
			if len(got) == want[schema] {
				out[schema] = got
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s 观看者 %v，期望 %d 个（%v）", schema, got, want[schema], names(viewers))
			}
			time.Sleep(playersPollInterval) // 轮询间隔，不是等结果：数量由接口内容判断，上面有总时限
		}
		if other := playersList(t, srv, schema, playersOther); len(other) != 0 {
			t.Fatalf("%s 下另一路流出现了观看者 %v", schema, other)
		}
	}
	return out
}

// names 返回观看连接的名字，用在失败信息里。
func names(viewers []*playerViewer) []string {
	out := make([]string, 0, len(viewers))
	for _, v := range viewers {
		out = append(out, v.name+"@"+v.schema)
	}
	return out
}

// TestMediaPlayerListProtocols 在同一路流上依次接入 RTSP、WebRTC、HTTP-TS、HTTP-fMP4、HTTP-FLV 观众，
// 每一步按协议核对观看者的数量和类型，再逐个退出，退出后对应的观看者必须消失，别的协议和别的流不受影响。
func TestMediaPlayerListProtocols(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0"))
	c.Doc("按协议列出观看者", func(srv harness.Server) (any, error) {
		rtcPublisher(t, c)
		port := rtpOpen(c, "port", "0", "stream_id", playersOther)
		rtpSend(t, rtpUDPConn(t, port), rtpPackets(t, 0x1919), false)
		hlsWaitOnline(t, c, "rtsp", playersOther, true)
		out := map[string]any{}
		var viewers []*playerViewer
		out["none"] = playersSnapshot(t, srv, nil)
		for _, add := range []func() *playerViewer{
			func() *playerViewer { return playersRTSP(t, srv) },
			func() *playerViewer { return playersWebRTC(t, c) },
			func() *playerViewer { return playersHTTP(t, srv, "http-ts", "ts", ".live.ts") },
			func() *playerViewer { return playersHTTP(t, srv, "http-fmp4", "fmp4", ".live.mp4") },
			func() *playerViewer { return playersHTTP(t, srv, "http-flv", "rtmp", ".live.flv") },
		} {
			v := add()
			viewers = append(viewers, v)
			out["join_"+v.name] = playersSnapshot(t, srv, viewers)
		}
		for len(viewers) > 0 {
			v := viewers[0]
			viewers = viewers[1:]
			v.stop()
			out["leave_"+v.name] = playersSnapshot(t, srv, viewers)
		}
		out["empty"] = shellAPI(t, srv, "getMediaPlayerList", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "rtp", "stream", playersStream)
		out["missing"] = shellAPI(t, srv, "getMediaPlayerList", "schema", "ts", "vhost", "__defaultVhost__", "app", "rtp", "stream", "nonexistent")
		return out, nil
	})
}
