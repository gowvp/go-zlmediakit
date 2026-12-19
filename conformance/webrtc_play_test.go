package conformance

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	pion "github.com/pion/webrtc/v4"
)

// rtcPublisher 建一条通过 GB28181 接入的 H264 源，等待 RTSP 流登记后才开始协商。
func rtcPublisher(t *testing.T, c *harness.Case) {
	t.Helper()
	port := rtpOpen(c, "port", "0", "stream_id", "rtc18")
	rtpSend(t, rtpUDPConn(t, port), rtpPackets(t, 0x1818), false)
	hlsWaitOnline(t, c, "rtsp", "rtc18", true)
}

// rtcPeer 只声明待测的编码，避免默认的多编码列表掩盖不支持的组合。
func rtcPeer(t *testing.T, video, audio string, options ...func(*pion.API)) (*pion.PeerConnection, string) {
	t.Helper()
	se := pion.SettingEngine{}
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	pc, err := pion.NewAPI(append([]func(*pion.API){pion.WithSettingEngine(se)}, options...)...).NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pc.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, mime := range []string{video, audio} {
		if mime == "" {
			continue
		}
		rtcReceiveCodec(t, pc, mime)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	return pc, rtcOrderExtmaps(offer.SDP)
}

// rtcOffer 发送原始 offer，保留全部错误字段，便于逐项对照。
func rtcOffer(srv harness.Server, offer string) (map[string]any, error) {
	resp, err := (&http.Client{Timeout: rtpPollTimeout}).Post(srv.HTTPBaseURL()+rtcPlay, "application/sdp", strings.NewReader(offer))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() // 尽力清理：释放请求资源
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s %s", resp.Status, b)
	}
	var answer map[string]any
	if err = json.Unmarshal(b, &answer); err != nil {
		return nil, err
	}
	return answer, nil
}

// rtcOrderExtmaps 固定 pion 遍历映射时产生的随机顺序，扩展的编号和内容不变。
func rtcOrderExtmaps(raw string) string {
	lines := strings.Split(raw, "\r\n")
	for i := 0; i < len(lines); i++ {
		if !strings.HasPrefix(lines[i], "a=extmap:") {
			continue
		}
		end := i + 1
		for end < len(lines) && strings.HasPrefix(lines[end], "a=extmap:") {
			end++
		}
		slices.Sort(lines[i:end])
		i = end - 1
	}
	return strings.Join(lines, "\r\n")
}

// rtcAnswerDoc 保留完整 SDP 和错误响应。端口必须是同一配置端口，ID 必须是 ICE 用户名。
func rtcAnswerDoc(t *testing.T, c *harness.Case, answer map[string]any, local bool) {
	t.Helper()
	if s, ok := answer["sdp"].(string); ok {
		id, ok := answer["id"].(string)
		if !ok || id == "" || !strings.Contains(s, "a=ice-ufrag:"+id+"\r\n") {
			t.Fatal("会话标识与 ICE 用户名不符")
		}
		s = strings.ReplaceAll(s, " "+strconv.Itoa(c.Server().Ports().RTCUDP)+" ", " <port> ")
		s = strings.ReplaceAll(s, "a=rtcp:"+strconv.Itoa(c.Server().Ports().RTCUDP)+" ", "a=rtcp:<port> ")
		s = strings.ReplaceAll(s, "a=ice-ufrag:"+id+"\r\n", "a=ice-ufrag:<id>\r\n")
		if local {
			// 容器看到的是网桥 IP，Go 版看到回环 IP，候选基础标识由这个地址派生。
			m := regexp.MustCompile(`c=IN IP4 ([0-9.]+)`).FindStringSubmatch(s)
			if len(m) != 2 || net.ParseIP(m[1]) == nil {
				t.Fatal("本机地址缺失", s)
			}
			s = strings.ReplaceAll(s, m[1], "<local>")
			s = regexp.MustCompile(`a=candidate:[0-9a-f]{8} `).ReplaceAllString(s, "a=candidate:<local-hash> ")
		}
		// 会话起点、证书和密码由双方各自生成，SSRC 从随机起点分配。
		s = regexp.MustCompile(`o=- [0-9]+ [0-9]+ `).ReplaceAllString(s, "o=- <session> <timestamp> ")
		s = regexp.MustCompile(`a=fingerprint:sha-256 ([A-F0-9]{2}:){31}[A-F0-9]{2}`).ReplaceAllString(s, "a=fingerprint:sha-256 <cert>")
		s = regexp.MustCompile(`a=ice-pwd:[A-Za-z0-9+/]{24}`).ReplaceAllString(s, "a=ice-pwd:<pwd>")
		s = regexp.MustCompile(`a=ssrc:[0-9]+ `).ReplaceAllString(s, "a=ssrc:<ssrc> ")
		answer["sdp"] = s
		answer["id"] = "<id>"
	}
	c.Doc("answer", func(harness.Server) (any, error) { return answer, nil })
}

// TestWebRTCCodecs 在同一条 H264 源上核对各类 offer 的协商和拒绝行为。
func TestWebRTCCodecs(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0"))
	rtcPublisher(t, c)
	ipPost(c, rtcPlay, "application/sdp", rtcInvalid)
	for _, pair := range [][2]string{{pion.MimeTypeH264, ""}, {pion.MimeTypeH265, pion.MimeTypeOpus}, {pion.MimeTypeVP8, pion.MimeTypePCMA}, {pion.MimeTypeVP9, pion.MimeTypePCMU}, {pion.MimeTypeAV1, ""}, {pion.MimeTypeH264, pion.MimeTypeOpus}} {
		_, offer := rtcPeer(t, pair[0], pair[1])
		answer, err := rtcOffer(c.Server(), offer)
		if err != nil {
			t.Fatal(err)
		}
		c.Note(pair[0] + " " + pair[1])
		rtcAnswerDoc(t, c, answer, false)
	}
}

// TestWebRTCCandidates 覆盖空与多地址，单地址和实际打洞由 TestWebRTCPlay 验证。
func TestWebRTCCandidates(t *testing.T) {
	for name, ips := range map[string]string{"local": "", "multiple": "127.0.0.1,192.0.2.8"} {
		t.Run(name, func(t *testing.T) {
			c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", ips), hlsOverlay("general", "wait_add_track_ms", "0"))
			rtcPublisher(t, c)
			_, offer := rtcPeer(t, pion.MimeTypeH264, "")
			var prev any
			for range 2 {
				ans, err := rtcOffer(c.Server(), offer)
				if err != nil {
					t.Fatal(err)
				}
				if prev == ans["id"] {
					t.Fatal("重复 offer 没有独立会话", ans)
				}
				prev = ans["id"]
				rtcAnswerDoc(t, c, ans, ips == "")
			}
		})
	}
}

// rtcReceiveCodec 只接收指定格式，H264 使用允许分片的模式以便校验大帧。
func rtcReceiveCodec(t *testing.T, pc *pion.PeerConnection, mime string) {
	t.Helper()
	kind := pion.RTPCodecTypeAudio
	if strings.HasPrefix(mime, "video/") {
		kind = pion.RTPCodecTypeVideo
	}
	tr, err := pc.AddTransceiverFromKind(kind, pion.RTPTransceiverInit{Direction: pion.RTPTransceiverDirectionRecvonly})
	if err != nil {
		t.Fatal(err)
	}
	var prefs []pion.RTPCodecParameters
	for _, p := range tr.Receiver().GetParameters().Codecs {
		if strings.EqualFold(mime, p.MimeType) && (mime != pion.MimeTypeH264 || strings.Contains(p.SDPFmtpLine, "packetization-mode=1")) {
			prefs = append(prefs, p)
			break
		}
	}
	if len(prefs) == 0 {
		t.Fatal("未注册编码", mime)
	}
	if err := tr.SetCodecPreferences(prefs); err != nil {
		t.Fatal(err)
	}
}
