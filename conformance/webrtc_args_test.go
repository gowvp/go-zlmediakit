package conformance

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	pion "github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

const (
	// 固定的回环地址让两端生成相同的候选标识，端口随测试台实际分配。
	argsUDP = "a=candidate:a5a82204 1 udp %d 127.0.0.1 %d typ host"
	argsTCP = "a=candidate:30f55f5a 1 tcp %d 127.0.0.1 %d typ host tcptype passive"
	// 测试只接收能放入一个常规以太网帧的反馈包。
	argsPacketSize = 1500
	argsPush       = rtcPath + "type=push&app=live&stream="
)

// argsServer 让信令和反馈共用独立的回环端口，避免候选里的请求值触发外部连接。
func argsServer(t *testing.T, prefer, bitrate string) harness.Server {
	t.Helper()
	return harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("rtc", "preferred_tcp", prefer),
		hlsOverlay("rtc", "rembBitRate", bitrate), hlsOverlay("general", "wait_add_track_ms", "0"),
		hlsOverlay("protocol", "continue_push_ms", "0"),
	}})
}

// argsExchange 核对两类入口各自的成功响应，返回原始 SDP 和实际删除地址。
func argsExchange(t *testing.T, s harness.Server, path, offer string) (string, string) {
	t.Helper()
	status, body, loc := whipRequest(t, s.HTTPBaseURL()+path, offer)
	if strings.HasPrefix(path, rtcPath) {
		var a struct{ Type, ID, SDP string }
		if status != http.StatusOK || json.Unmarshal([]byte(body), &a) != nil || a.Type != "answer" || a.ID == "" || !strings.Contains(a.SDP, "a=ice-ufrag:"+a.ID+"\r\n") {
			t.Fatal(status, body)
		}
		return a.SDP, loc
	}
	if status != http.StatusCreated || loc == "" {
		t.Fatal(status, body)
	}
	return body, loc
}

// argsCheck 逐行检查完整候选，包括顺序、地址、优先级、端口和 TCP 模式。
func argsCheck(t *testing.T, answer string, twcc bool, want ...string) {
	t.Helper()
	var got []string
	for line := range strings.SplitSeq(answer, "\r\n") {
		if strings.HasPrefix(line, "a=candidate:") {
			got = append(got, line)
		}
	}
	// 固定官方版虽关闭主轨 TWCC，RTX 仍宣告 transport-cc，故按主轨载荷号检查。
	_, video, ok := strings.Cut(answer, "m=video ")
	fields := strings.Fields(video)
	if !ok || len(fields) < 3 {
		t.Fatal("缺少视频载荷号")
	}
	pt := fields[2]
	cc := strings.Contains(answer, "a=rtcp-fb:"+pt+" transport-cc\r\n")
	ext := strings.Contains(answer, "transport-wide-cc")
	t.Logf("候选 %v，TWCC=%t 扩展=%t", got, cc, ext)
	if !slices.Equal(got, want) || cc != twcc || ext != twcc {
		t.Fatalf("期望候选 %v，TWCC=%t", want, twcc)
	}
}

// TestRTCArgs 对照固定官方镜像的单项和组合结果，明确区分默认候选与请求指定的候选。
func TestRTCArgs(t *testing.T) {
	s := argsServer(t, "1", "0")
	p := s.Ports().RTCUDP
	normal := []string{fmt.Sprintf(argsUDP, 110, p), fmt.Sprintf(argsTCP, 115, p)}
	offer := whipOffer(t)
	for _, tc := range []struct {
		name, q string
		twcc    bool
		lines   []string
	}{
		{"default", "", true, normal},
		{"prefer", "&preferred_tcp=0", true, []string{normal[0], fmt.Sprintf(argsTCP, 105, p)}},
		{"udp", "&cand_udp=127.0.0.1:5001", true, []string{fmt.Sprintf(argsUDP, 120, 5001)}},
		{"tcp", "&cand_tcp=127.0.0.1:5002", true, []string{fmt.Sprintf(argsTCP, 100, 5002)}},
		{"rate", "&remb_bitrate=800000", false, normal},
		{"all", "&cand_udp=127.0.0.1:5001&cand_tcp=127.0.0.1:5002&preferred_tcp=true&remb_bitrate=512000", false, []string{fmt.Sprintf(argsUDP, 100, 5001), fmt.Sprintf(argsTCP, 120, 5002)}},
		{"invalid", "&cand_udp=bad&cand_tcp=1:2:3&preferred_tcp=&remb_bitrate=bad", true, normal},
		{"ports", "&cand_udp=127.0.0.1:-1&cand_tcp=127.0.0.1:65537", true, []string{fmt.Sprintf(argsUDP, 120, 65535), fmt.Sprintf(argsTCP, 100, 1)}},
		{"ip", "&cand_udp=127.0.0.2:5003", true, []string{"a=candidate:4db24dda 1 udp 120 127.0.0.2 5003 typ host"}},
		{"empty", "&cand_udp=&cand_tcp=&preferred_tcp=&remb_bitrate=", true, normal},
		{"sentinel", "&remb_bitrate=-1", true, normal},
		{"bad", "&preferred_tcp=bad&remb_bitrate=0&cand_udp=" + strings.Repeat("x", 1024), true, []string{normal[0], fmt.Sprintf(argsTCP, 105, p)}},
		{"split", "&cand_tcp=::1:123", true, []string{"a=candidate:5ff63de7 1 tcp 100 1 123 typ host tcptype passive"}},
		{"addr", "&cand_udp=127.0.0.2:bad", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer, loc := argsExchange(t, s, argsPush+tc.name+tc.q, offer)
			if loc != "" {
				t.Fatal("原生接口不应返回删除地址")
			}
			argsCheck(t, answer, tc.twcc, tc.lines...)
		})
	}
}

// TestRTCArgsIsolation 同一服务并行播放，删除后再建会话，保证单次参数不会写回配置。
// 允许超长：两个播放器共享同一条源，保留并行播放、删除和回查配置的完整顺序。
func TestRTCArgsIsolation(t *testing.T) {
	harness.RequireFFmpeg(t)
	s := argsServer(t, "0", "0")
	p := s.Ports().RTCUDP
	src := shellAPI(t, s, "openRtpServer", "port", "0", "stream_id", "rtc18")
	port, ok := src["port"].(float64)
	if !ok || port == 0 {
		t.Fatal(src)
	}
	rtpSend(t, rtpUDPConn(t, int(port)), rtpPackets(t, 0x1818), false)
	shellWaitFor(t, "H264 源上线", func() bool {
		return shellAPI(t, s, "isMediaOnline", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "rtp", "stream", "rtc18")["online"] == true
	})
	t.Run("play", func(t *testing.T) {
		for _, tc := range []struct {
			path             string
			prefer, udp, tcp int
		}{
			{"/index/api/whep?app=rtp&stream=rtc18", 1, 100, 120}, {rtcPlay, 0, 120, 100},
		} {
			t.Run(fmt.Sprint(tc.prefer), func(t *testing.T) {
				t.Parallel()
				pc, offer := rtcPeer(t, pion.MimeTypeH264, "")
				r := rtcReceiver{pc, make(chan *pion.TrackRemote, 1)}
				pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { r.track <- tr })
				q := fmt.Sprintf("&preferred_tcp=%d&cand_udp=127.0.0.1:%d&cand_tcp=127.0.0.1:%d&remb_bitrate=800000", tc.prefer, p, p)
				answer, loc := argsExchange(t, s, tc.path+q, offer)
				argsCheck(t, answer, false, fmt.Sprintf(argsUDP, tc.udp, p), fmt.Sprintf(argsTCP, tc.tcp, p))
				if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
					t.Fatal(err)
				}
				decodeFlowRTC(t, r)
				if loc != "" {
					argsDelete(t, loc)
				}
			})
		}
	})
	if res := shellAPI(t, s, "closeRtpServer", "stream_id", "rtc18"); res["hit"] != float64(1) {
		t.Fatal(res)
	}
	cfg := shellAPI(t, s, "getServerConfig")["data"].([]any)[0].(map[string]any)
	if cfg["rtc.preferred_tcp"] != "0" || cfg["rtc.rembBitRate"] != "0" || cfg["rtc.externIP"] != "127.0.0.1" {
		t.Fatal("会话参数写回了全局配置")
	}
	answer, loc := argsExchange(t, s, whipURL+"defaults", whipOffer(t))
	argsCheck(t, answer, true, fmt.Sprintf(argsUDP, 110, p), fmt.Sprintf(argsTCP, 105, p))
	argsDelete(t, loc)
}

// argsDelete 错令牌不能删，原令牌成功一次后失效。
func argsDelete(t *testing.T, loc string) {
	t.Helper()
	if code, b, next := whipRequest(t, loc+"bad", ""); code != http.StatusUnauthorized || b != "token incorrect" || next != "" {
		t.Fatalf("错令牌 DELETE %d %s", code, b)
	}
	if code, b, next := whipRequest(t, loc, ""); code != http.StatusOK || b != "" || next != "" {
		t.Fatalf("删除失败 %d %s", code, b)
	}
	// 官方版已连接会话异步释放，在彻底释放前仍可能接受同一令牌。
	shellWaitFor(t, "删除后会话消失", func() bool {
		code, b, next := whipRequest(t, loc, "")
		if code == http.StatusOK && b == "" && next == "" {
			return false
		}
		if code != http.StatusNotFound || b != "id not found" || next != "" {
			t.Fatalf("重复删除 %d %s", code, b)
		}
		return true
	})
}

// TestRTCArgsFeedback 在三个真实推流会话里核对收到的 REMB 和推流 SSRC，再检查服务关闭后的端口。
// 允许超长：子测试结束后才会释放服务端口，同一测试跟踪分配和重新绑定。
func TestRTCArgsFeedback(t *testing.T) {
	harness.RequireFFmpeg(t)
	var ports harness.Ports
	if !t.Run("push", func(t *testing.T) {
		s := argsServer(t, "0", "400000")
		ports = s.Ports()
		t.Run("zero", func(t *testing.T) {
			answer, loc := argsExchange(t, s, whipURL+"zero&remb_bitrate=0", whipOffer(t))
			argsCheck(t, answer, true, fmt.Sprintf(argsUDP, 110, ports.RTCUDP), fmt.Sprintf(argsTCP, 105, ports.RTCTCP))
			argsDelete(t, loc)
		})
		for _, tc := range []struct {
			path string
			rate float32
		}{
			{whipURL + "fast&remb_bitrate=800000", 800000},
			{argsPush + "slow&remb_bitrate=256000", 256000},
			{whipURL + "default", 400000},
		} {
			t.Run(fmt.Sprint(tc.rate), func(t *testing.T) {
				t.Parallel()
				argsFeedback(t, s, tc.path, tc.rate)
			})
		}
	}) {
		return
	}
	shellWaitFor(t, "回收共享 UDP 和 TCP 端口", func() bool {
		udp, err := net.ListenPacket("udp4", fmt.Sprintf("127.0.0.1:%d", ports.RTCUDP))
		if err != nil {
			return false
		}
		defer udp.Close() // 尽力清理：归还探测端口
		tcp, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", ports.RTCTCP))
		if err != nil {
			return false
		}
		defer tcp.Close() // 尽力清理：归还探测端口
		return true
	})
}

// argsFeedback 从握手完成开始持续发送真实 H264，保证反馈来自当前请求对应的会话。
// 允许超长：发送和反馈读取共用一个客户端，函数返回时统一释放连接。
func argsFeedback(t *testing.T, s harness.Server, path string, rate float32) {
	t.Helper()
	var se pion.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	pc, err := pion.NewAPI(pion.WithSettingEngine(se), pion.WithInterceptorRegistry(&interceptor.Registry{})).NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close() // 尽力清理：释放推流端
	track := codecTrack(t, pc, pion.MimeTypeH264)
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	answer, loc := argsExchange(t, s, path, rtcOrderExtmaps(offer.SDP))
	if !strings.Contains(answer, " goog-remb") {
		t.Fatal("没有协商 REMB")
	}
	if err = pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "推流 DTLS 握手", func() bool { return pc.ConnectionState() == pion.PeerConnectionStateConnected })
	frames := rtcProbePackets(t, "h264_320x240_15.h264")
	sender := pc.GetSenders()[0]
	done := make(chan error, 1)
	go func() { done <- argsReadREMB(sender, rate, s.Target() == harness.TargetOracle) }()
	tick := time.NewTicker(layerFrameInterval)
	defer tick.Stop()
	for i := 0; ; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("实收 REMB %.0f，SSRC %d", rate, sender.GetParameters().Encodings[0].SSRC)
			if loc != "" {
				argsDelete(t, loc)
			}
			return
		case <-tick.C:
			if err := track.WriteSample(media.Sample{Data: frames[i%len(frames)].Data, Duration: layerFrameInterval}); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// argsReadREMB 逐个检查实际反馈包，避免只检查 SDP 协商结果。
func argsReadREMB(sender *pion.RTPSender, rate float32, oracle bool) error {
	if err := sender.SetReadDeadline(time.Now().Add(rtcDeadline)); err != nil {
		return err
	}
	for {
		var b [argsPacketSize]byte
		n, _, err := sender.Read(b[:])
		if err != nil {
			return err
		}
		raw := b[:n]
		// 官方版在 REMB 的保留字段里重复填写媒体 SSRC，Pion 只接受零。先核对再清零，由库解析其余字段。
		if n >= 20 && string(raw[12:16]) == "REMB" && oracle {
			if binary.BigEndian.Uint32(raw[8:12]) != uint32(sender.GetParameters().Encodings[0].SSRC) {
				return fmt.Errorf("官方 REMB 的媒体 SSRC 不符")
			}
			clear(raw[8:12])
		}
		packets, err := rtcp.Unmarshal(raw)
		if err != nil {
			return err
		}
		for _, p := range packets {
			switch r := p.(type) {
			case *rtcp.TransportLayerCC:
				return fmt.Errorf("启用 REMB 仍收到 TWCC")
			case *rtcp.ReceiverEstimatedMaximumBitrate:
				if r.Bitrate != rate || !slices.Equal(r.SSRCs, []uint32{uint32(sender.GetParameters().Encodings[0].SSRC)}) {
					return fmt.Errorf("收到 %v，期望 %.0f", r, rate)
				}
				return nil
			}
		}
	}
}
