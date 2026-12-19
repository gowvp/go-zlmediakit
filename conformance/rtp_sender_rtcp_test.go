package conformance

import (
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

const (
	// senderSRInterval 和 senderRRTimeout 是官方接口固定的报告间隔和超时，按发包时刻触发。
	senderSRInterval = 5 * time.Second
	senderRRTimeout  = 30 * time.Second
	// senderPace 每次送五个 20ms 音频帧，保持收流在线并限制超时检测的间隔。
	senderPace = 250 * time.Millisecond
)

// TestRTPSenderInvalidType 使用在线媒体源触发类型检查，核实错误文字和优先级。
func TestRTPSenderInvalidType(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "验证外发封装类型错误"})
	senderSource(t, c, "sender", rtpPackets(t, 1)[:senderPrime], false)
	for _, value := range []string{"-1", "3", "999"} {
		rtpHTTP(c, senderAPI("startSendRtpPassive", "ssrc", "1", "type", value))
	}
}

// senderPair 让接收端占有一对相邻的真实 UDP 端口，便于从 RTP 端口加一收发 RTCP。
func senderPair(t *testing.T) (*net.UDPConn, *net.UDPConn) {
	t.Helper()
	for range 10 {
		data, err := net.ListenUDP("udp4", &net.UDPAddr{})
		if err != nil {
			t.Fatal(err)
		}
		addr := data.LocalAddr().(*net.UDPAddr)
		control, err := net.ListenUDP("udp4", &net.UDPAddr{Port: addr.Port + 1})
		if err == nil {
			t.Cleanup(func() { _ = data.Close() })    // 尽力清理：释放接收端口
			t.Cleanup(func() { _ = control.Close() }) // 尽力清理：释放控制端口
			return data, control
		}
		if err := data.Close(); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("没有可用的相邻端口")
	return nil, nil
}

// senderReports 核对 SR 的 SSRC、计数和时机，只给第二路回 RR，第一路保留为超时对照。
func senderReports(t *testing.T, control *net.UDPConn, elapsed time.Duration, seen map[uint32]uint32) {
	t.Helper()
	var buf [1500]byte
	if err := control.SetReadDeadline(time.Now().Add(10 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	for {
		n, addr, err := control.ReadFromUDP(buf[:])
		if e, ok := err.(net.Error); ok && e.Timeout() {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		packets := rtp.ParseRTCP(buf[:n])
		if len(packets) != 1 || packets[0].PT != rtp.RTCPTypeSR {
			t.Fatalf("SR 报文异常 %x", buf[:n])
		}
		sr := packets[0]
		if elapsed < senderSRInterval || sr.SSRC != 102 && sr.SSRC != 103 || sr.PacketCount <= seen[sr.SSRC] || sr.OctetCount == 0 {
			t.Fatalf("SR 时间或计数异常 %v %+v", elapsed, sr)
		}
		seen[sr.SSRC] = sr.PacketCount
		if sr.SSRC == 103 {
			rr := rtp.NewRecvContext(nil).CreateRR(88, 102)
			if _, err := control.WriteToUDP(rr, addr); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestRTPSenderRTCP 同时推送不回报、持续回报和默认关闭的三路，只允许第一路因 RR 超时而退出。
func TestRTPSenderRTCP(t *testing.T) {
	h := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "检查 UDP 外发报告、续期和超时退出", Start: harness.StartOptions{Hook: h, HookNames: []string{"on_send_rtp_stopped"}}})
	pkts, err := rtptest.PSRTP(nil, rtptest.Options{SSRC: 88, Audio: &rtptest.Audio{Stream: mpegps.StreamG711A, FrameBytes: 160, Fill: 0x59, IntervalMs: 20, Count: 800}})
	if err != nil {
		t.Fatal(err)
	}
	src := senderSource(t, c, "voice", pkts[:20], false)
	data, control := senderPair(t)
	c.SetVar("sink", strconv.Itoa(data.LocalAddr().(*net.UDPAddr).Port))
	for _, id := range []string{"101", "102", "103"} {
		req := harness.API("startSendRtp", "vhost", "__defaultVhost__", "app", "rtp", "stream", "voice", "ssrc", id, "type", "0", "pt", "8", "only_audio", "1", "is_udp", "1")
		req.Target += "&dst_url={{hook.hostname}}&dst_port={{sink}}"
		if id != "103" {
			req.Target += "&udp_rtcp_timeout=1"
		}
		senderStart(t, c, req)
	}
	checkSenderReports(t, src, control, pkts[20:], h)
	senderObserveHook(c, 1)
	rtpHTTP(c, harness.API("listRtpSender", "vhost", "__defaultVhost__", "app", "rtp", "stream", "voice"))
	rtpHTTP(c, harness.API("stopSendRtp", "vhost", "__defaultVhost__", "app", "rtp", "stream", "voice"))
}

// checkSenderReports 以事件和超时控制约 130 批发包，避免用固定等待猜测服务器何时发出通知。
func checkSenderReports(t *testing.T, src net.Conn, control *net.UDPConn, packets [][]byte, h *harness.HookServer) {
	start := time.Now()
	tick := time.NewTicker(senderPace)
	defer tick.Stop()
	seen := make(map[uint32]uint32)
	for now := range tick.C {
		elapsed := now.Sub(start)
		if elapsed > senderRRTimeout+senderWait || len(packets) < 5 {
			t.Fatal("未收到 RR 超时通知")
		}
		rtpSend(t, src, packets[:5], false)
		packets = packets[5:]
		senderReports(t, control, elapsed, seen)
		if elapsed > senderSRInterval+senderWait && len(seen) != 2 {
			t.Fatalf("未收到两路 SR，实际 %v", seen)
		}
		if len(h.Records()) > 0 {
			if elapsed < senderRRTimeout-senderPace {
				t.Fatalf("过早收到超时通知 %v", elapsed)
			}
			if elapsed > senderRRTimeout+2*senderPace {
				return
			}
		}
	}
}
