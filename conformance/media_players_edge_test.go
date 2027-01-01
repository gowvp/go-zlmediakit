package conformance

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	pion "github.com/pion/webrtc/v4"
)

const (
	// edgeObserve 是等一个状态保持不变、或者等延迟发生的观察窗口，窗口内每隔 edgePoll 采样一次。
	edgeObserve = time.Second
	// edgePoll 是采样间隔，是否到位由接口内容判断。
	edgePoll = 100 * time.Millisecond
	// edgeKickWindow 是 WebRTC 观看者被踢出后的观察总时长，官方版实测约 3 秒消失、4 秒重建空会话，留出余量到 6 秒。
	edgeKickWindow = 6 * time.Second
)

// edgeOverlays 是这组用例共用的配置：本机回环作为 WebRTC 候选，首条轨道立刻登记。
func edgeOverlays() []harness.ConfigOverlay {
	return []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0")}
}

// edgeView 按 scheme（http、https、ws、wss）建立 rtp/rtc18 的长连接观看，读到 200 或 101 才算成功，返回关闭函数。
// 自签名证书只用在本地对照台，所以跳过校验。
func edgeView(t *testing.T, srv harness.Server, scheme, suffix string) func() {
	t.Helper()
	base := srv.HTTPBaseURL()
	if scheme == "https" || scheme == "wss" {
		base = "https://" + harness.ServerAddr(srv, srv.Ports().HTTPS)
	}
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/rtp/"+playersStream+suffix, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if scheme == "ws" || scheme == "wss" {
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // 仅连接本地对照台自签名证书
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusSwitchingProtocols {
		cancel()
		t.Fatalf("%s%s 播放失败 %s", scheme, suffix, resp.Status)
	}
	go func() {
		_, _ = io.Copy(io.Discard, resp.Body) // 尽力清理：只管把数据读掉，连接关闭后自然结束
	}()
	return func() {
		cancel()
		_ = resp.Body.Close() // 尽力清理：关闭即退出观看
	}
}

// edgePlayers 返回 rtp/rtc18 在四个协议下的观看者记录，键是协议名。
func edgePlayers(t *testing.T, srv harness.Server) map[string][]map[string]any {
	t.Helper()
	out := map[string][]map[string]any{}
	for _, schema := range playersSchemas {
		out[schema] = playersRow(t, srv, schema, "rtp", playersStream, "__defaultVhost__")
	}
	return out
}

// edgeTotal 数观看者总数。
func edgeTotal(p map[string][]map[string]any) int {
	n := 0
	for _, rows := range p {
		n += len(rows)
	}
	return n
}

// edgeWaitPlayers 轮询到观看者总数等于 want 并返回快照，超过 playersTimeout 判失败。
func edgeWaitPlayers(t *testing.T, srv harness.Server, want int) map[string][]map[string]any {
	t.Helper()
	deadline := time.Now().Add(playersTimeout)
	for {
		p := edgePlayers(t, srv)
		if edgeTotal(p) == want {
			return p
		}
		if time.Now().After(deadline) {
			t.Fatalf("观看者总数 %d，期望 %d：%v", edgeTotal(p), want, p)
		}
		time.Sleep(edgePoll) // 轮询间隔，不是等结果：数量由接口内容判断，上面有总时限
	}
}

// edgeTypes 把各协议下观看者的 typeid 排序后返回，用来比较不关心具体地址的情形。
func edgeTypes(p map[string][]map[string]any) map[string][]string {
	out := map[string][]string{}
	for schema, rows := range p {
		out[schema] = playersRowTypes(rows)
	}
	return out
}

// edgeCheckAll 核对每个观看者都能在 getAllSession 里按 identifier 找到同一条会话，并返回这些会话的 typeid（排序）。
func edgeCheckAll(t *testing.T, srv harness.Server, p map[string][]map[string]any) []string {
	t.Helper()
	sessions := playersSessions(t, srv)
	var kinds []string
	for _, rows := range p {
		for _, row := range rows {
			playersCheckSession(t, srv, row, sessions, &playerViewer{})
			kinds = append(kinds, sessions[row["identifier"].(string)]["typeid"].(string))
		}
	}
	slices.Sort(kinds)
	return kinds
}

// edgeHold 在 window 内持续采样 cond，任何一次不成立就返回 false；整个窗口内都成立才返回 true。
// 用来观察「某个状态在一段时间内保持不变」，窗口是协议观察需要的时长，不是等结果。
func edgeHold(window time.Duration, cond func() bool) bool {
	end := time.Now().Add(window)
	for time.Now().Before(end) {
		if !cond() {
			return false
		}
		time.Sleep(edgePoll) // 采样间隔，窗口总时长由 window 决定
	}
	return true
}

// TestMediaPlayerListSecure 同一路流上依次接入 HTTP、HTTPS、WS、WSS 的 FLV 观众：
// 每一步核对观看者列表里的 typeid，以及它们在 getAllSession 里同一条会话的 typeid（加密连接是 toolkit::SessionWithSSL<...>）；
// 再逐个踢出，被踢的观众从列表和会话表里消失。
func TestMediaPlayerListSecure(t *testing.T) {
	c := rtcCase(t, nil, edgeOverlays()...)
	c.Doc("加密与 WebSocket 观看者", func(srv harness.Server) (any, error) {
		rtcPublisher(t, c)
		out := map[string]any{}
		var stops []func()
		defer func() {
			for _, stop := range stops {
				stop()
			}
		}()
		for _, scheme := range []string{"http", "https", "ws", "wss"} {
			stops = append(stops, edgeView(t, srv, scheme, ".live.flv"))
			p := edgeWaitPlayers(t, srv, len(stops))
			out["join_"+scheme] = map[string]any{"players": edgeTypes(p), "sessions": edgeCheckAll(t, srv, p)}
		}
		var ids []string
		for _, row := range edgePlayers(t, srv)["rtmp"] {
			ids = append(ids, row["identifier"].(string))
		}
		kicked := map[string]any{}
		for i, id := range ids {
			kicked[fmt.Sprintf("kick_%d", i)] = shellAPI(t, srv, "kick_session", "id", id)["code"]
			kicked[fmt.Sprintf("gone_%d", i)] = playersWaitGone(t, srv, []string{id})
		}
		out["kick"] = kicked
		out["after_kick"] = edgeTotal(edgePlayers(t, srv))
		return out, nil
	})
}

// edgeFFmpegView 用 ffmpeg 当加密观众（RTSPS 或 RTMPS），返回关闭函数。
func edgeFFmpegView(t *testing.T, url string, rtsp bool) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	args := []string{"-v", "error"}
	if rtsp {
		args = append(args, "-rtsp_transport", "tcp")
	}
	args = append(args, "-tls_verify", "0", "-i", url, "-f", "null", "-")
	p := exec.CommandContext(ctx, "ffmpeg", args...)
	var logs strings.Builder
	p.Stderr = &logs
	if err := p.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = p.Wait() // 尽力清理：进程被取消时返回错误是正常的
		close(done)
	}()
	return func() {
		cancel()
		<-done
	}
}

// TestMediaPlayerListSecureRTSP RTSPS 和 RTMPS 观众在观看者列表和会话表里的 typeid，
// 官方版实测都带 toolkit::SessionWithSSL<...> 前缀。
func TestMediaPlayerListSecureRTSP(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, k := range []struct {
		name string
		rtsp bool
		opt  harness.StartOptions
	}{
		{"rtsps", true, harness.StartOptions{EnableRTSPS: true}},
		{"rtmps", false, harness.StartOptions{EnableRTMPS: true}},
	} {
		t.Run(k.name, func(t *testing.T) {
			k.opt.ExtraOverlays = edgeOverlays()
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "加密观众", Start: k.opt})
			c.Doc("加密观众类型", func(srv harness.Server) (any, error) {
				rtcPublisher(t, c)
				stop := edgeFFmpegView(t, k.name+"://"+harness.ServerAddr(srv, srv.Ports().Shell)+"/rtp/"+playersStream, k.rtsp)
				defer stop()
				p := edgeWaitPlayers(t, srv, 1)
				return map[string]any{"players": edgeTypes(p), "sessions": edgeCheckAll(t, srv, p)}, nil
			})
		})
	}
}

// viewRTSP 是一条带完整控制流程的 RTSP 观看连接，可以单步发 PLAY、PAUSE、TEARDOWN。
type viewRTSP struct {
	t       *testing.T
	c       *rtspwire.Client
	url     string
	session string
	cseq    int
}

// viewRTSPDial 完成 DESCRIBE 和 SETUP，用 tcp 交织或 udp 单播，返回还没 PLAY 的会话。
func viewRTSPDial(t *testing.T, srv harness.Server, path, transport string) *viewRTSP {
	t.Helper()
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	cl, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cl.Close() }) // 尽力清理：用例结束释放连接
	e := &viewRTSP{t: t, c: cl, url: "rtsp://" + addr + path}
	r := e.do("DESCRIBE")
	control := playersControl(r.Body, e.url)
	r = e.doURL("SETUP", control, [2]string{"Transport", transport})
	if v, ok := r.Header("Session"); ok {
		e.session = splitSession(v)
	}
	return e
}

// do 发一个请求到流地址，要求收到响应。
func (e *viewRTSP) do(method string) *rtspwire.Response {
	e.t.Helper()
	return e.doURL(method, e.url)
}

// doURL 发一个请求到指定地址并读响应；已有会话号时自动带上 Session 头。
func (e *viewRTSP) doURL(method, url string, headers ...[2]string) *rtspwire.Response {
	e.t.Helper()
	e.cseq++
	if e.session != "" {
		headers = append(headers, [2]string{"Session", e.session})
	}
	if err := e.c.Write(rtspwire.Request(method, url, e.cseq, headers, "")); err != nil {
		e.t.Fatal(err)
	}
	r, err := e.c.ReadControl(playersHTTPTimeout)
	if err != nil {
		e.t.Fatalf("RTSP %s 失败: %v", method, err)
	}
	return r
}

// edgeRTSPPlayers 返回某路流 rtsp 协议下的观看者 identifier 列表。
func edgeRTSPPlayers(t *testing.T, srv harness.Server, app, stream string) []string {
	t.Helper()
	var ids []string
	for _, row := range playersRow(t, srv, "rtsp", app, stream, "__defaultVhost__") {
		ids = append(ids, row["identifier"].(string))
	}
	return ids
}

// edgeRTSPStep 记录动作之后观看者的数量和 identifier 是否与第一次 PLAY 时相同。
// 观看者数量先等到 want，再保持一个观察窗口，确认状态稳定而不是一闪而过。
func edgeRTSPStep(t *testing.T, srv harness.Server, status int, first *string, want int) map[string]any {
	t.Helper()
	cond := func() bool { return len(edgeRTSPPlayers(t, srv, "rtp", playersStream)) == want }
	// TEARDOWN 响应可能早于会话资源清理，等真实列表达到目标后再观察完整稳定窗口。
	deadline := time.Now().Add(playersTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("RTSP 观看者未达到期望数量 %d", want)
		}
		time.Sleep(edgePoll) // 轮询接口，等待有总时限
	}
	ok := edgeHold(edgeObserve, cond)
	ids := edgeRTSPPlayers(t, srv, "rtp", playersStream)
	same := false
	if len(ids) == 1 {
		if *first == "" {
			*first = ids[0]
		}
		same = ids[0] == *first
	}
	return map[string]any{"status": status, "stable": ok, "players": len(ids), "same_identifier": same}
}

// TestMediaPlayerListRTSPControl RTSP 观众依次 PLAY、PAUSE、TEARDOWN：PLAY 后在列表里，PAUSE 后仍保留且 identifier 不变，
// TEARDOWN 后消失；TCP 交织和 UDP 单播各一遍。官方版对直播流的 PAUSE 是空操作，再发 PLAY 的响应要等新的 RTP 到达才发出，一次性推流没有新包，所以不比较「再 PLAY」；PAUSE 后再 PLAY 不重复登记由 `internal/rtspserver/viewer_test.go` 覆盖。
func TestMediaPlayerListRTSPControl(t *testing.T) {
	for _, tc := range []struct{ name, transport string }{
		{"tcp", "RTP/AVP/TCP;unicast;interleaved=0-1"},
		{"udp", "RTP/AVP;unicast;client_port=45000-45001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := rtcCase(t, nil, edgeOverlays()...)
			c.Doc("RTSP 观看者的 PLAY、PAUSE、TEARDOWN", func(srv harness.Server) (any, error) {
				rtcPublisher(t, c)
				e := viewRTSPDial(t, srv, "/rtp/"+playersStream, tc.transport)
				first := ""
				out := map[string]any{}
				out["play"] = edgeRTSPStep(t, srv, e.doURL("PLAY", e.url).Status, &first, 1)
				out["pause"] = edgeRTSPStep(t, srv, e.doURL("PAUSE", e.url).Status, &first, 1)
				out["teardown"] = edgeRTSPStep(t, srv, e.doURL("TEARDOWN", e.url).Status, &first, 0)
				return out, nil
			})
		})
	}
}

// TestMediaPlayerListMP4 加载录像文件后，RTSP 点播观众登记在这路点播流的列表里，退出后消失。
func TestMediaPlayerListMP4(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestMediaPlayerListMP4", NeedsLocal: true, Mutates: "复制录像并加载 live/flv41"})
	c.Doc("准备录像", func(srv harness.Server) (any, error) { vodFixture(t, srv); return true, nil })
	c.HTTP(recordGet(vodBase+"loadMP4File?secret={{secret}}"+vodTuple+"&enable_hls=0&file_repeat=1&file_path="+vodDir+"clip.mp4"), snapParamsRules()...)
	c.Doc("RTSP 点播观看者", func(srv harness.Server) (any, error) {
		shellWaitFor(t, "点播双轨", func() bool {
			m := shellAPI(t, srv, "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", "flv41")
			tracks, ok := m["tracks"].([]any)
			return ok && len(tracks) == 2
		})
		out := map[string]any{}
		e := viewRTSPDial(t, srv, "/live/flv41", "RTP/AVP/TCP;unicast;interleaved=0-1")
		out["play"] = e.doURL("PLAY", e.url).Status
		rows := playersRow(t, srv, "rtsp", "live", "flv41", "__defaultVhost__")
		shellWaitFor(t, "点播观看者出现", func() bool {
			rows = playersRow(t, srv, "rtsp", "live", "flv41", "__defaultVhost__")
			return len(rows) == 1
		})
		out["types"] = playersRowTypes(rows)
		sessions := playersSessions(t, srv)
		playersCheckSession(t, srv, rows[0], sessions, &playerViewer{})
		out["session_type"] = sessions[rows[0]["identifier"].(string)]["typeid"]
		out["teardown"] = e.doURL("TEARDOWN", e.url).Status
		shellWaitFor(t, "点播观看者退出", func() bool { return len(playersRow(t, srv, "rtsp", "live", "flv41", "__defaultVhost__")) == 0 })
		out["after"] = 0
		return out, nil
	})
}

// edgeRTCPeer 建立 WebRTC 观众；loopOnly 为真时只用回环候选，让服务端只看到一个对端地址。返回连接和状态读取函数。
func edgeRTCPeer(t *testing.T, c *harness.Case) *pion.PeerConnection {
	t.Helper()
	se := pion.SettingEngine{}
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	se.SetInterfaceFilter(func(name string) bool { return name == "lo0" || name == "lo" })
	pc, offer := rtcPeer(t, pion.MimeTypeH264, "", pion.WithSettingEngine(se))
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
	sdp, _ := ans["sdp"].(string)
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: sdp}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-got:
	case <-time.After(playersTimeout):
		t.Fatal("WebRTC 播放没有连通")
	}
	return pc
}

// edgeStat 读 getStatistic 里的 UdpSession 和 Socket。
func edgeStat(t *testing.T, srv harness.Server) (udp, sock float64) {
	t.Helper()
	data, _ := shellAPI(t, srv, "getStatistic")["data"].(map[string]any)
	udp, _ = data["UdpSession"].(float64)
	sock, _ = data["Socket"].(float64)
	return udp, sock
}

// edgeWebRTCSessions 数会话表里 WebRTC 会话的条数。
func edgeWebRTCSessions(t *testing.T, srv harness.Server) int {
	t.Helper()
	n := 0
	for _, row := range playersSessions(t, srv) {
		if row["typeid"] == "mediakit::WebRtcSession" {
			n++
		}
	}
	return n
}

// TestMediaPlayerListWebRTCKick WebRTC 观众（客户端只含回环候选，服务端只看到一个对端地址）：
// 出现后 getStatistic 的 UdpSession 和 Socket 各加一、会话表多一条 WebRtcSession；
// kick_session 之后观众和会话先保留一段时间再消失，客户端连接始终保持 connected，对端继续发包时会话被重建但不再是观看者。
func TestMediaPlayerListWebRTCKick(t *testing.T) {
	c := rtcCase(t, nil, edgeOverlays()...)
	c.Doc("WebRTC 观看者的统计与踢出", func(srv harness.Server) (any, error) {
		rtcPublisher(t, c)
		out := map[string]any{}
		udp0, sock0 := edgeStat(t, srv)
		pc := edgeRTCPeer(t, c)
		defer func() { _ = pc.Close() }() // 尽力清理：用例结束关闭客户端
		p := edgeWaitPlayers(t, srv, 1)
		first := p["rtsp"][0]["identifier"].(string)
		udp1, sock1 := edgeStat(t, srv)
		out["join"] = map[string]any{"udp_delta": udp1 - udp0, "socket_delta": sock1 - sock0, "sessions": edgeWebRTCSessions(t, srv), "players": edgeTypes(p)}
		out["kick"] = shellAPI(t, srv, "kick_session", "id", first)["code"]
		start := time.Now()
		samples := map[string]any{}
		for _, at := range []time.Duration{time.Second, 2 * time.Second, 4500 * time.Millisecond, edgeKickWindow} {
			time.Sleep(time.Until(start.Add(at))) // 按固定时刻采样：观察的就是踢出之后随时间的变化
			rows := edgePlayers(t, srv)["rtsp"]
			same := len(rows) == 1 && rows[0]["identifier"] == first
			samples[fmt.Sprintf("t%dms", at.Milliseconds())] = map[string]any{
				"players": len(rows), "same_identifier": same, "sessions": edgeWebRTCSessions(t, srv), "client": pc.ConnectionState().String(),
			}
		}
		out["after_kick"] = samples
		return out, nil
	})
}
