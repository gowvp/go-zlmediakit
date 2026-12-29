package conformance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/pion/rtp/codecs"
	pion "github.com/pion/webrtc/v4"
)

const (
	// 固定 offer 来自 test_webrtc_regression，保留零端口和唯一的 mid，避免普通音视频轨掩盖协商失败。
	regressionHeader = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\na=group:BUNDLE 0\r\n"
	regressionICE    = "c=IN IP4 0.0.0.0\r\na=ice-ufrag:remoteUfrag\r\na=ice-pwd:remotePassword1234567890\r\n" +
		"a=fingerprint:sha-256 00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF\r\na=setup:actpass\r\na=mid:0\r\n"
	regressionBundle = regressionHeader + "a=msid-semantic: WMS\r\nm=application 0 UDP/DTLS/SCTP webrtc-datachannel\r\n" + regressionICE + "a=bundle-only\r\na=sctp-port:5000\r\n"
	regressionVideo  = regressionHeader + "m=video 9 UDP/TLS/RTP/SAVPF 96\r\n" + regressionICE + "a=recvonly\r\na=rtcp-mux\r\na=rtpmap:96 H264/90000\r\na=fmtp:96 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f\r\n"
	// 真实摄像机只写 PT。对照组保留两项参数，避免把所有 fmtp 一律丢弃。
	regressionCamera = "v=0\r\no=- 1109162014219182 1109162014219192 IN IP4 127.0.0.1\r\ns=Media Presentation\r\nc=IN IP4 0.0.0.0\r\nt=0 0\r\na=range:npt=now-\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=fmtp:96"
	regressionParams = " packetization-mode=1;profile-level-id=420029"
	regressionPlay   = rtcPath + "type=play&app=live&stream=camera"
)

// TestWebRTCRegression 按上游四个回归分别建立真实服务，每一项单独运行时也能验证生产入口。
func TestWebRTCRegression(t *testing.T) {
	t.Run("Bundle", regressionDataChannel)
	t.Run("Location", regressionLocation)
	t.Run("Camera", regressionFmtp)
	t.Run("Play", regressionPlayback)
}

// regressionAnswer 要求原生接口产生有效应答，不能把 HTTP 200 或请求里的属性当成协商结果。
func regressionAnswer(t *testing.T, s harness.Server, path, offer string) string {
	t.Helper()
	status, body, loc := whipRequest(t, s.HTTPBaseURL()+path, offer)
	var a struct {
		Code               int
		Type, ID, SDP, Msg string
	}
	if err := json.Unmarshal([]byte(body), &a); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || loc != "" || a.Code != 0 || a.Type != "answer" || a.ID == "" || !strings.Contains(a.SDP, "a=ice-ufrag:"+a.ID+"\r\n") {
		t.Fatal("协商失败", status, a.Code, a.Msg)
	}
	return a.SDP
}

// regressionDataChannel 直接验证唯一数据段。官方镜像不带 SCTP，Go 的可用数据通道按已登记差异保留。
func regressionDataChannel(t *testing.T) {
	const path = rtcPath + "type=push&app=live&stream=data"
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target == harness.TargetOracle {
		// 固定镜像去掉唯一的数据段后没有可用的 BUNDLE。完整保留 HTTP 错误金样，不用内部端口 0 代替实际响应。
		// 保留两种镜像各自的 Server 构建时间。
		name := "TestWebRTCRegression__Bundle"
		if harness.OraclePlatform() == "linux/arm64" {
			name += "_arm64"
		}
		c := harness.NewCase(t, harness.CaseOptions{Name: name, NeedsLocal: true, Mutates: "协商单独数据通道", Start: harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1")}}})
		resp := ipPost(c, path, "application/sdp", regressionBundle)
		code, ok := resp.JSONString("code")
		msg, hasMsg := resp.JSONString("msg")
		if resp.Status != http.StatusOK || !ok || code != "-400" || !hasMsg || !strings.Contains(msg, "只支持group BUNDLE模式") {
			t.Fatal("官方 SCTP 拒绝路径异常", resp.Status, code, msg)
		}
		t.Log("未启用 SCTP", code, msg)
		return
	}
	s := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("rtc", "datachannel_echo", "1"), hlsOverlay("rtc", "timeoutSec", "2")}})
	regressionRejectedData(t, s, path)
	answer := regressionAnswer(t, s, path, regressionBundle)
	media := fmt.Sprintf("m=application %d UDP/DTLS/SCTP webrtc-datachannel\r\n", s.Ports().RTCUDP)
	if strings.Count(answer, "\nm=") != 1 || !strings.Contains(answer, media) || !strings.Contains(answer, "a=mid:0\r\n") ||
		!strings.Contains(answer, "a=group:BUNDLE 0\r\n") || !strings.Contains(answer, "a=sctp-port:5000\r\n") {
		t.Fatal("数据通道未进入 BUNDLE")
	}
	t.Log("公开应答使用监听端口", s.Ports().RTCUDP, "BUNDLE 0")
	regressionEcho(t, s, path)
}

// regressionRejectedData 只有合法的独立数据段能放行，不能将无效的零端口或缺少 SCTP 参数的输入也算作活跃轨道。
func regressionRejectedData(t *testing.T, s harness.Server, path string) {
	for _, offer := range []string{
		strings.ReplaceAll(regressionBundle, "a=bundle-only\r\n", ""),
		strings.ReplaceAll(regressionBundle, "a=group:BUNDLE 0", "a=group:BUNDLE 1"),
		strings.ReplaceAll(regressionBundle, "a=sctp-port:5000\r\n", ""),
		regressionBundle + "a=inactive\r\n",
	} {
		status, body, loc := whipRequest(t, s.HTTPBaseURL()+path, offer)
		var a struct {
			Code         int
			ID, SDP, Msg string
		}
		if err := json.Unmarshal([]byte(body), &a); err != nil {
			t.Fatal(err)
		}
		if status != http.StatusOK || a.Code != -400 || loc != "" || a.ID != "" || a.SDP != "" || a.Msg == "" {
			t.Fatal("不应接受无效数据段", status, a.Code)
		}
	}
}

// regressionEcho 保留 Pion 的真实证书，按固定用例将唯一媒体段改为零端口 bundle-only，再验证通道双向收发。
func regressionEcho(t *testing.T, s harness.Server, path string) {
	pc := whipPionConnection(t)
	dc, err := pc.CreateDataChannel("standalone", nil)
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	received := make(chan pion.DataChannelMessage, 4)
	dc.OnOpen(func() { close(ready) })
	dc.OnMessage(func(m pion.DataChannelMessage) { received <- m })
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	raw := strings.Replace(offer.SDP, "m=application 9 ", "m=application 0 ", 1)
	if raw == offer.SDP || strings.Count(raw, "\nm=") != 1 {
		t.Fatal("未构造独立数据段")
	}
	answer := regressionAnswer(t, s, path, raw+"a=bundle-only\r\n")
	if err = pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(rtcDeadline):
		t.Fatal("未收到单独数据通道打开事件")
	}
	// 半秒一次真实回显，持续超过配置的两秒空闲期，防止活跃的数据端被当作无媒体发布回收。
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for range 5 {
		<-tick.C
		rtcCheckEcho(t, dc, received, "1")
	}
}

// regressionLocation 使用服务端返回的真实凭证，分别验证转义后的未知 id、错令牌及合法注销。
func regressionLocation(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"))
	s := c.Server()
	status, answer, loc := whipRequest(t, s.HTTPBaseURL()+whipURL+"escape", whipOffer(t))
	u, err := url.Parse(loc)
	if err != nil || status != http.StatusCreated || !strings.HasPrefix(loc, s.HTTPBaseURL()+"/index/api/delete_webrtc?") {
		t.Fatal("创建删除地址失败", status)
	}
	q, err := url.ParseQuery(u.RawQuery)
	id, token := q.Get("id"), q.Get("token")
	if err != nil || len(q) != 2 || id == "" || token == "" || q.Encode() != u.RawQuery || !strings.Contains(answer, "a=ice-ufrag:"+id+"\r\n") {
		t.Fatal("删除地址未正确编码或与会话不符")
	}
	prefix := s.HTTPBaseURL() + u.Path + "?"
	for i, req := range []string{prefix + "id=Ab%2B%2F9&token=token%2B%2F9", prefix + "id=" + url.QueryEscape(id) + "&token=token%2B%2F9", loc} {
		code, body, next := whipRequest(t, req, "")
		if next != "" || code != []int{http.StatusNotFound, http.StatusUnauthorized, http.StatusOK}[i] {
			t.Fatalf("第 %d 次删除返回 %d", i+1, code)
		}
		whipDoc(c, "delete", []any{code, body})
	}
}

// regressionSource 通过 RTSP 直通保留摄像机原始描述，用真实样片的带内 SPS、PPS 让视频就绪。
func regressionSource(t *testing.T, c *harness.Case, name, params string) string {
	t.Helper()
	frames := rtcProbePackets(t, "h264_320x240_15.h264")
	if len(frames) == 0 {
		t.Fatal("缺少 H264 帧")
	}
	pub, raw := inbandPublish(t, c.Server(), name, regressionCamera+params+"\r\na=control:trackID=1\r\n", 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(whipPionTick)
		defer tick.Stop()
		pay := &codecs.H264Payloader{DisableStapA: true}
		var seq uint16
		// 每帧逐个发送 RTP 分片，开销与样片字节数成正比。
		for n := uint32(0); ; n++ {
			select {
			case <-t.Context().Done():
				return
			case <-tick.C:
			}
			parts := pay.Payload(whipPionPayloadSize, frames[int(n)%len(frames)].Data)
			for _, pkt := range whipPionPackets(false, n, &seq, parts) {
				data := proxyDirectPacketBytes(96, proxyDirectVideoSSRC, pkt.Timestamp, pkt.SequenceNumber, pkt.Marker, pkt.Payload)
				if err := pub.SendInterleaved(0, data); err != nil {
					t.Error(err)
					return
				}
			}
		}
	}()
	t.Cleanup(func() { <-done })
	codecOnline(t, c.Server(), name, true)
	return raw
}

// regressionFmtp 从服务端 DESCRIBE 读回 PT、编码与参数，用两路真实发布排除无条件补写或删掉 fmtp。
func regressionFmtp(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("rtsp", "directProxy", "1"), hlsOverlay("general", "wait_add_track_ms", "0"))
	for i, params := range []string{"", regressionParams} {
		raw := regressionSource(t, c, "camera"+strconv.Itoa(i), params)
		s := c.Server()
		got := describeBridge(t, harness.ServerAddr(s, s.Ports().RTSP), raw)
		if strings.Count(got, "\nm=") != 1 || !strings.Contains(got, "m=video 0 RTP/AVP 96\r\n") || !strings.Contains(got, "a=rtpmap:96 H264/90000\r\n") || strings.Count(got, "a=fmtp:") != 1 || !strings.Contains(got, "a=fmtp:96"+params+"\r\n") {
			t.Fatal("摄像机描述不符", got)
		}
		whipDoc(c, "camera", []any{96, "H264/90000", params})
	}
}

// regressionPlayback 先按上游固定 offer 检查选中的编码，再用独立客户端连同一无参数源并核验媒体。
func regressionPlayback(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("rtsp", "directProxy", "1"), hlsOverlay("general", "wait_add_track_ms", "0"))
	regressionSource(t, c, "camera", "")
	answer := regressionAnswer(t, c.Server(), regressionPlay, regressionVideo)
	if !strings.Contains(answer, " UDP/TLS/RTP/SAVPF 96\r\n") || !strings.Contains(answer, "a=rtpmap:96 H264/90000\r\n") || !strings.Contains(answer, "a=sendonly\r\n") {
		t.Fatal("未选中 H264 视频", answer)
	}
	// RTSP 直通的第一批缓存可能从 IDR 开始，不含前面的 SPS/PPS。让真实解码器等到带内参数到达。
	b := openChrome(t)
	var offer string
	b.eval(t, `offer("camera / H264",false)`, &offer)
	actual := regressionAnswer(t, c.Server(), regressionPlay, offer)
	b.eval(t, "pc.setRemoteDescription({type:'answer',sdp:"+strconv.Quote(actual)+"})", nil)
	v := b.observe(t, func(v chromeStats) bool { return v.Frames >= chromeMinFrames && v.Presented >= chromeMinFrames })
	if v.Codec != "video/H264" {
		t.Fatal("浏览器未实际解码 H264", v)
	}
	whipDoc(c, "H264", []any{v.Codec, v.Width, v.Height})
}
