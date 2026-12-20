package conformance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
	"github.com/pion/rtp"
	pion "github.com/pion/webrtc/v4"
)

const (
	// talkPath 固定同名流和返向格式，只让应用名决定发给哪个设备。
	talkPath = rtcPath + "type=talk&stream=voice&data_type=0&pt=8&ssrc=13001&app="
	// talkSamples 是 8 kHz PCMA 单声道 20 毫秒的样本数。
	talkSamples = 160
	// talkInterval 对讲两端按真实采样节奏发包，避免一次性把整段语音塞进 UDP。
	talkInterval = 20 * time.Millisecond
	// talkFrames 在两端各取连续 200 毫秒，严格检查采样内容和包序。
	talkFrames = 10
	// talkGroup 对应默认 rtp_proxy.rtp_g711_dur_ms=100，设备每包收五帧。
	talkGroup = 5
	// talkPrime 给解复用器提供足够的完整帧以注册源。
	talkPrime = 20
	// talkLiveFrames 连续送 2.4 秒媒体，覆盖本用例设置的两秒会话超时。
	talkLiveFrames = 120
)

// talkServer 隔离鉴权和流注册，禁止自动补静音掩盖源没有音轨的情况。
func talkServer(t *testing.T, h *harness.HookServer) harness.Server {
	t.Helper()
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target.External() {
		t.Skip("对讲需要独占收流端口和鉴权配置")
	}
	return harness.StartServer(t, harness.StartOptions{Hook: h, HookNames: []string{"on_play"}, ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("rtc", "timeoutSec", "2"),
		hlsOverlay("protocol", "add_mute_audio", "0"), hlsOverlay("general", "wait_add_track_ms", "0"),
		hlsOverlay("general", "maxStreamWaitMS", "300"), hlsOverlay("hook", "timeoutSec", "1"), hlsOverlay("hook", "retry", "0"),
	}})
}

// talkPost 直接读原生接口，验证错误响应没有泄露可用会话。
func talkPost(t *testing.T, srv harness.Server, path, offer string) map[string]any {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "POST", srv.HTTPBaseURL()+path, strings.NewReader(offer))
	if err != nil {
		t.Fatal(err)
	}
	// 官方参数异常会主动断开连接，让下一条 POST 使用新连接。
	req.Close = true
	req.Header.Set("Content-Type", "application/sdp")
	resp, err := (&http.Client{Timeout: rtcDeadline}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() // 尽力清理：读取完响应后释放连接
	var obj map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&obj); err != nil || resp.StatusCode != 200 {
		t.Fatalf("talk HTTP %d %v", resp.StatusCode, err)
	}
	return obj
}

// talkSource 通过设备实际推流的连接接收回传，避免把别的外发端口当成成功。
func talkSource(t *testing.T, srv harness.Server, app, only string, pkts [][]byte) net.Conn {
	t.Helper()
	res := shellAPI(t, srv, "openRtpServer", "app", app, "stream_id", "voice", "only_track", only, "port", "0")
	port, ok := res["port"].(float64)
	if !ok || port <= 0 {
		t.Fatal(res)
	}
	c := rtpUDPConn(t, int(port))
	rtpSend(t, c, pkts, false)
	talkReaders(t, srv, app, 0)
	return c
}

// talkReaders 同时核对源在线和订阅人数，防止源被误删时把零读者判成通过。
func talkReaders(t *testing.T, srv harness.Server, app string, want int) {
	t.Helper()
	shellWaitFor(t, fmt.Sprintf("%s 的读者数为 %d", app, want), func() bool {
		res := shellAPI(t, srv, "getMediaInfo", "vhost", "__defaultVhost__", "app", app, "stream", "voice", "schema", "rtsp")
		return res["code"] == float64(0) && res["totalReaderCount"] == float64(want)
	})
}

// talkPeer 只声明一个 PCMA 双向音轨，保证上下行实际协商到同一采样率。
func talkPeer(t *testing.T) (*pion.PeerConnection, *pion.TrackLocalStaticRTP, string) {
	t.Helper()
	var se pion.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	pc, err := pion.NewAPI(pion.WithSettingEngine(se)).NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pc.Close(); err != nil {
			t.Error(err)
		}
	})
	cap := pion.RTPCodecCapability{MimeType: pion.MimeTypePCMA, ClockRate: 8000, Channels: 1}
	mic, err := pion.NewTrackLocalStaticRTP(cap, "mic", "browser")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := pc.AddTransceiverFromTrack(mic)
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.SetCodecPreferences([]pion.RTPCodecParameters{{RTPCodecCapability: cap, PayloadType: 8}}); err != nil {
		t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	return pc, mic, rtcOrderExtmaps(offer.SDP)
}

// TestWebRTCTalkErrors 验证参数、播放鉴权、查流和协商顺序，只有获准的请求能看到源信息。
func TestWebRTCTalkErrors(t *testing.T) {
	harness.RequireFFmpeg(t)
	h := harness.StartHookServer(t)
	srv := talkServer(t, h)
	_, _, offer := talkPeer(t)
	if res := talkPost(t, srv, talkPath+"rtp", ""); res["code"] != float64(-400) || !strings.Contains(fmt.Sprint(res["msg"]), "!offer.empty()") {
		t.Fatal(res)
	}
	for _, path := range []string{rtcPath + "type=talk&app=rtp", rtcPath + "type=talk&stream=voice"} {
		res := talkPost(t, srv, path, offer)
		if res["code"] != float64(-300) || res["msg"] != `Required parameter missed: "app", "stream"` {
			t.Fatal(res)
		}
	}
	h.SetHandler(hlsPlayHook, harness.HookHandler{Body: []byte(`{"code":0}`)})
	if res := talkPost(t, srv, talkPath+"rtp&secret=wrong", offer); res["code"] != float64(-400) || res["msg"] != "stream not found" {
		t.Fatal(res)
	}
	conn := talkSource(t, srv, "rtp", "2", rtpPackets(t, 139))
	talkDenied(t, srv, h, offer)
	h.SetHandler(hlsPlayHook, harness.HookHandler{Body: []byte(`{"code":0}`)})
	res := talkPost(t, srv, talkPath+"rtp", rtcInvalid)
	if res["code"] != float64(-400) || !strings.Contains(fmt.Sprint(res["msg"]), "!origin.empty()") {
		t.Fatal(res)
	}
	peer := talkConnect(t, srv, "rtp", "recvonly")
	peer.speak(t, conn, talkTone(8))
	peer.close(t, srv)
	talkRelease(t, srv, conn, "rtp")
}

// talkDenied 在源已可用时检查拒绝、非法响应和超时都不会授予连接。
func talkDenied(t *testing.T, srv harness.Server, h *harness.HookServer, offer string) {
	t.Helper()
	for _, tc := range []struct {
		reply, msg string
		delay      time.Duration
	}{

		{`{"code":-1,"msg":"forbidden"}`, `[auth failed]: code:-1 msg:"forbidden"`, 0},
		{"not json", "[parse json failed]", 0},
		{`{"code":0}`, "[network err]", 3 * time.Second},
	} {
		h.SetHandler(hlsPlayHook, harness.HookHandler{Headers: []harness.Header{hdr("Content-Type", "application/json")}, Body: []byte(tc.reply), Delay: tc.delay})
		res := talkPost(t, srv, talkPath+"rtp&secret=wrong", offer)
		if res["code"] != float64(-400) || !strings.HasPrefix(fmt.Sprint(res["msg"]), tc.msg) || res["id"] != nil || res["sdp"] != nil {
			t.Fatal(res)
		}
	}
	talkReaders(t, srv, "rtp", 0)
}

// talkRelease 要求原端口重新绑定成功，检查发送器是否仍持有已关闭的设备连接。
func talkRelease(t *testing.T, srv harness.Server, conn net.Conn, app string) {
	t.Helper()
	port := conn.RemoteAddr().(*net.UDPAddr).Port
	res := shellAPI(t, srv, "closeRtpServer", "app", app, "stream_id", "voice")
	if res["hit"] != float64(1) {
		t.Fatal(res)
	}
	shellWaitFor(t, "回传端口可复用", func() bool {
		res := shellAPI(t, srv, "openRtpServer", "app", app, "stream_id", "again", "port", strconv.Itoa(port))
		return res["code"] == float64(0) && res["port"] == float64(port)
	})
}

// talkClient 持有浏览器的收发两端，便于在两个同名流都在线时检查串流。
type talkClient struct {
	pc      *pion.PeerConnection
	mic     *pion.TrackLocalStaticRTP
	tracks  chan *pion.TrackRemote
	app, id string
}

// talkConnect 检查稳定的 SDP 字段。凭据和端口由本次真实 ICE、DTLS 握手验证。
func talkConnect(t *testing.T, srv harness.Server, app, direction string) *talkClient {
	t.Helper()
	pc, mic, offer := talkPeer(t)
	c := &talkClient{pc: pc, mic: mic, app: app, tracks: make(chan *pion.TrackRemote, 1)}
	pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { c.tracks <- tr })
	res := talkPost(t, srv, talkPath+app, offer)
	sdp, _ := res["sdp"].(string)
	c.id, _ = res["id"].(string)
	if c.id == "" || res["type"] != "answer" || res["code"] != float64(0) || !strings.Contains(sdp, "a="+direction+"\r\n") || !strings.Contains(sdp, "a=rtpmap:8 PCMA/8000/1\r\n") {
		t.Fatal(res)
	}
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: sdp}); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "对讲 DTLS 握手", func() bool { return pc.ConnectionState() == pion.PeerConnectionStateConnected })
	if direction == "sendrecv" {
		talkReaders(t, srv, app, 1)
	}
	return c
}

// talkTone 用两个极性相反的 A 律采样生成方波，半周期不同即可辨别设备和话筒。
func talkTone(half int) []byte {
	data := make([]byte, talkSamples)
	for i := range data {
		data[i] = 0x85 ^ byte(i/half%2<<7)
	}
	return data
}

// talkDecode 对设备和浏览器实收负载解码，避免只看协议头判断语音传输成功。
func talkDecode(t *testing.T, raw, want []byte, where string) {
	t.Helper()
	if !bytes.Equal(raw, bytes.Repeat(want, talkFrames)) {
		t.Fatalf("%s 音频串流或样本损坏，实收 %d 字节", where, len(raw))
	}
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-f", "alaw", "-ar", "8000", "-i", "pipe:0", "-f", "s16le", "pipe:1")
	cmd.Stdin = bytes.NewReader(raw)
	pcm, err := cmd.Output()
	if err != nil || len(pcm) != len(raw)*2 || bytes.Equal(pcm, make([]byte, len(pcm))) {
		t.Fatalf("%s 解码 %d 字节，%v", where, len(pcm), err)
	}
	t.Logf("%s PCMA 8000 Hz %d 帧 %d ms", where, talkFrames, len(pcm)/16)
}

// speak 从浏览器发话，按目标收流连接上的回包校验 PT、SSRC、时钟和音色。
func (c *talkClient) speak(t *testing.T, conn net.Conn, tone []byte) {
	t.Helper()
	ticker := time.NewTicker(talkInterval)
	defer ticker.Stop()
	for i := range talkFrames + 3 {
		<-ticker.C
		pkt := &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: uint16(i + 1), Timestamp: uint32((i + 1) * talkSamples)}, Payload: tone}
		if err := c.mic.WriteRTP(pkt); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.SetReadDeadline(time.Now().Add(senderWait)); err != nil {
		t.Fatal(err)
	}
	var data []byte
	var last rtp.Header
	for i := range talkFrames / talkGroup {
		var pkt rtp.Packet
		var buf [1500]byte
		n, err := conn.Read(buf[:])
		if err != nil {
			t.Fatalf("%s 话筒回传第 %d 包 %v", c.app, i, err)
		}
		if err := pkt.Unmarshal(buf[:n]); err != nil {
			t.Fatal(err)
		}
		if pkt.PayloadType != 8 || pkt.SSRC != 13001 || i > 0 && (pkt.SequenceNumber-last.SequenceNumber != 1 || pkt.Timestamp-last.Timestamp != talkSamples*talkGroup) {
			t.Fatalf("设备回包头异常 %v → %v", last, pkt.Header)
		}
		data = append(data, pkt.Payload...)
		last = pkt.Header
	}
	talkDecode(t, data, tone, c.app+" 设备收话筒")
}

// listen 从已解密轨道读取连续的真实设备音频，确认收听的源和编码一致。
func (c *talkClient) listen(t *testing.T, want []byte) {
	t.Helper()
	select {
	case tr := <-c.tracks:
		if tr.Codec().MimeType != pion.MimeTypePCMA || tr.Codec().ClockRate != 8000 {
			t.Fatal(tr.Codec())
		}
		if err := tr.SetReadDeadline(time.Now().Add(senderWait)); err != nil {
			t.Fatal(err)
		}
		var data []byte
		var seq uint16
		for i := range talkFrames {
			pkt, _, err := tr.ReadRTP()
			if err != nil {
				t.Fatal(err)
			}
			if i > 0 && pkt.SequenceNumber != seq+1 {
				t.Fatal("下行音频不连续")
			}
			data = append(data, pkt.Payload...)
			seq = pkt.SequenceNumber
		}
		talkDecode(t, data, want, c.app+" 浏览器收设备")
	case <-time.After(senderWait):
		t.Fatal("未收到下行音频", c.app)
	}
}

// close 原生信令不发放删除令牌，用错误令牌确认会话从存活变为消失。
func (c *talkClient) close(t *testing.T, srv harness.Server) {
	t.Helper()
	addr := srv.HTTPBaseURL() + "/index/api/delete_webrtc?id=" + url.QueryEscape(c.id) + "&token=bad"
	if code, body, loc := whipRequest(t, addr, ""); code != 401 || body != "token incorrect" || loc != "" {
		t.Fatal(code, body, loc)
	}
	if err := c.pc.Close(); err != nil {
		t.Fatal(err)
	}
	talkReaders(t, srv, c.app, 0)
	shellWaitFor(t, "对讲会话释放", func() bool {
		code, body, loc := whipRequest(t, addr, "")
		return code == 404 && body == "id not found" && loc == ""
	})
}

// 允许超长：两个应用必须共用同一组设备连接，按顺序检验双向收发、复接和释放。
// TestWebRTCTalkMedia 保持两条同名不同应用的连接同时在线，交叉验证两个方向，再用原连接重新通话。
func TestWebRTCTalkMedia(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := talkServer(t, nil)
	type device struct {
		conn     net.Conn
		peer     *talkClient
		frames   [][]byte
		down, up []byte
	}
	var devices []device
	for i, app := range []string{"east", "west"} {
		d := device{down: talkTone(4 + i), up: talkTone(8 + 2*i)}
		pkts := talkPackets(t, uint32(130+i), d.down)
		d.conn = talkSource(t, srv, app, "1", pkts[:talkPrime])
		d.frames = pkts[talkPrime:]
		d.peer = talkConnect(t, srv, app, "sendrecv")
		devices = append(devices, d)
	}
	ticker := time.NewTicker(talkInterval)
	defer ticker.Stop()
	for i := range talkLiveFrames {
		<-ticker.C
		for _, d := range devices {
			rtpSend(t, d.conn, d.frames[i:i+1], false)
		}
	}
	for _, d := range devices {
		d.peer.listen(t, d.down)
		d.peer.speak(t, d.conn, d.up)
	}
	for _, d := range devices {
		d.peer.close(t, srv)
	}
	d := devices[0]
	again := talkConnect(t, srv, "east", "sendrecv")
	rtpSend(t, d.conn, d.frames[talkLiveFrames:], false)
	again.listen(t, d.down)
	again.speak(t, d.conn, talkTone(16))
	again.close(t, srv)
	for _, d := range devices {
		talkRelease(t, srv, d.conn, d.peer.app)
	}
}

// TestWebRTCTalkFlow 设备和话筒都真实收包，只有关闭时达标且订阅了下行的会话才能上报。
func TestWebRTCTalkFlow(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv, h := flowServer(t)
	rtmpApply(t, srv, "protocol.add_mute_audio", "0", "general.wait_add_track_ms", "0", "rtp_proxy.timeoutSec", "60")
	// 保持设备在线，避免收流端本身的关闭回调混入对讲报告。
	conn := talkSource(t, srv, "mic", "2", rtpPackets(t, 139))
	mic := talkConnect(t, srv, "mic", "recvonly")
	mic.speak(t, conn, talkTone(8))
	mic.close(t, srv)
	port := talkFlowRounds(t, srv, h)
	// 固定官方版销毁会话时可能拿不到媒体对端，按两端实测分别核验。
	if srv.Target() == harness.TargetOracle {
		if _, err := h.WaitFor(rtmpReportPath, 1, rtcDeadline); err == nil {
			t.Fatal("官方对讲流量行为变化", h.Records())
		}
		t.Log("官方对讲全部关闭后 8 秒内未上报")
		return
	}
	e := flowReports(t, h, 1)[0]
	params := strings.TrimPrefix(talkPath, rtcPath) + "live&session="
	if !*e.Player || e.Schema != "rtc" || e.Protocol != "rtc" || e.Stream != "voice" || !strings.HasPrefix(e.Params, params) || len(e.Params) == len(params) || e.Port != port || !net.ParseIP(e.IP).IsLoopback() || e.TotalBytes < 2*talkFrames*talkSamples {
		t.Fatalf("对讲报告不符 %+v，实际 ICE 端口 %d", e, port)
	}
}

// talkFlowRounds 在同一路设备上先拒绝播放、再只发信令，随后两次接通并在关闭前调高和调低阈值。
func talkFlowRounds(t *testing.T, srv harness.Server, h *harness.HookServer) int {
	t.Helper()
	down := talkTone(4)
	pkts := talkPackets(t, 130, down)
	conn := talkSource(t, srv, "live", "1", pkts[:talkPrime])
	_, _, offer := talkPeer(t)
	denyFlow(h, flowPlayPath)
	if res := talkPost(t, srv, talkPath+"live", offer); res["code"] != float64(-400) || res["id"] != nil || !strings.Contains(fmt.Sprint(res["msg"]), "denied") {
		t.Fatal(res)
	}
	h.SetHandler(flowPlayPath, harness.HookHandler{Body: []byte(`{"code":0}`)})
	if res := talkPost(t, srv, talkPath+"live", offer); res["code"] != float64(0) || res["id"] == nil {
		t.Fatal(res)
	}
	talkReaders(t, srv, "live", 0)
	port := 0
	for i, threshold := range []string{"1024", "1"} {
		client := talkConnect(t, srv, "live", "sendrecv")
		start := talkPrime + i*40
		rtpSend(t, conn, pkts[start:start+40], false)
		client.listen(t, down)
		client.speak(t, conn, talkTone(8))
		pair, err := client.pc.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
		if err != nil || pair == nil {
			t.Fatal(pair, err)
		}
		port = int(pair.Local.Port)
		rtmpApply(t, srv, "general.flowThreshold", threshold)
		client.close(t, srv)
		if err := client.pc.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return port
}

// talkPackets 用相同的 PS 封装生成不同音色的设备源，避免在流量测试里重复建流逻辑。
func talkPackets(t *testing.T, ssrc uint32, tone []byte) [][]byte {
	t.Helper()
	pkts, err := rtptest.PSRTP(nil, rtptest.Options{SSRC: ssrc, Audio: &rtptest.Audio{Stream: mpegps.StreamG711A, FrameBytes: talkSamples, Fill: 0x55, Count: talkPrime + talkLiveFrames + 40, IntervalMs: 20}})
	if err != nil {
		t.Fatal(err)
	}
	for k, pkt := range pkts {
		pkts[k] = bytes.ReplaceAll(pkt, bytes.Repeat([]byte{0x55}, talkSamples), tone)
	}
	return pkts
}

// TestWebRTCTalkMultiMismatch 只有 PCMU 的设备不能接受仅提供 PCMA 的对讲，避免把不匹配当成无音轨。
func TestWebRTCTalkMultiMismatch(t *testing.T) {
	srv := talkServer(t, nil)
	tracks := []rtptest.Audio{{Stream: mpegps.StreamG711U, FrameBytes: talkSamples, IntervalMs: multiStep, Fill: 61}}
	pkts, err := rtptest.AudioTracks(rtptest.Options{SSRC: 12345, BaseStamp: 90000}, tracks, talkPrime)
	if err != nil {
		t.Fatal(err)
	}
	conn := talkSource(t, srv, "west", "1", pkts)
	info := shellAPI(t, srv, "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "west", "stream", "voice")
	verifyMultiInfo(t, info, tracks)
	_, _, offer := talkPeer(t)
	res := talkPost(t, srv, talkPath+"west", offer)
	if res["code"] != float64(-400) || res["id"] != nil || res["sdp"] != nil || res["msg"] != "Assertion failed: (have_active_media, 必须确保最少有一个活跃的track), function checkValid, file /opt/media/ZLMediaKit/webrtc/Sdp.cpp, line 1393." {
		t.Fatal(res)
	}
	talkReaders(t, srv, "west", 0)
	talkRelease(t, srv, conn, "west")
}

// TestWebRTCTalkMulti 同一设备发布两种编码，只听选中的 PCMA，返向话筒不能被 PCMU 禁用。
func TestWebRTCTalkMulti(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := talkServer(t, nil)
	tracks := []rtptest.Audio{
		{Stream: mpegps.StreamG711A, FrameBytes: talkSamples, IntervalMs: multiStep, Fill: 11},
		{Stream: mpegps.StreamG711U, FrameBytes: talkSamples, IntervalMs: multiStep, Fill: 61},
	}
	pkts, err := rtptest.AudioTracks(rtptest.Options{SSRC: 12345, BaseStamp: 90000}, tracks, 60)
	if err != nil {
		t.Fatal(err)
	}
	prime := len(tracks) * talkPrime
	conn := talkSource(t, srv, "east", "0", pkts[:prime])
	for _, schema := range []string{"rtsp", "rtmp"} {
		info := shellAPI(t, srv, "getMediaInfo", "schema", schema, "vhost", "__defaultVhost__", "app", "east", "stream", "voice")
		verifyMultiInfo(t, info, tracks)
	}
	peer := talkConnect(t, srv, "east", "sendrecv")
	rtpSend(t, conn, pkts[prime:], false)
	peer.listen(t, bytes.Repeat([]byte{tracks[0].Fill}, talkSamples))
	peer.speak(t, conn, talkTone(8))
	peer.close(t, srv)
	talkRelease(t, srv, conn, "east")
}
