package conformance

import (
	"bytes"
	"context"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	pion "github.com/pion/webrtc/v4"
)

// rtcVideoMinBytes 是测试素材中连续 12 帧 H264 的保守下限，防止只统计握手和控制包。
const rtcVideoMinBytes = 30000

// TestFlowRTC 从真实 WHIP 推流播放两次，分别主动删除和断开对端，核对两名观众和一名推流者。
// 允许超长：同一推流的两次播放和销毁操作需要连续执行，确保二次删除不会影响重连。
func TestFlowRTC(t *testing.T) {
	harness.RequireFFmpeg(t)
	if out, err := exec.Command("ffmpeg", "-hide_banner", "-muxers").CombinedOutput(); err != nil || !bytes.Contains(out, []byte(" whip ")) {
		t.Skip("需要支持 WHIP 的 ffmpeg")
	}
	srv, h := flowServer(t)
	stop := whipStart(t, srv, "flow")
	waitRecordSource(t, srv, "flow", "rtsp", true)
	ports := map[int]bool{}
	for i := range 2 {
		pc, offer := rtcPeer(t, pion.MimeTypeH264, "")
		r := rtcReceiver{pc, make(chan *pion.TrackRemote, 1)}
		pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { r.track <- tr })
		code, answer, loc := whipRequest(t, srv.HTTPBaseURL()+whepURL+"flow", offer)
		if code != 201 || loc == "" {
			t.Fatal(code, answer)
		}
		if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
			t.Fatal(err)
		}
		decodeFlowRTC(t, r)
		if srv.Target() == harness.TargetGo {
			pair, err := pc.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
			if err != nil || pair == nil {
				t.Fatal(pair, err)
			}
			ports[int(pair.Local.Port)] = true
		}
		if i == 0 {
			if code, body, next := whipRequest(t, loc, ""); code != 200 || next != "" {
				t.Fatal(code, body)
			}
			// 官方版异步释放会话，重复请求可能命中正在释放的对象或已释放的对象。这里检查最终报告次数。
			if code, body, next := whipRequest(t, loc, ""); next != "" || (code != 404 && code != 200) {
				t.Fatal(code, body)
			}
		}
		if err := pc.Close(); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	waitRecordSource(t, srv, "flow", "rtsp", false)
	// 固定官方版在销毁传输前先移除 ICE 对端，三次实测均未上报。Go 版按业务要求保留断流前的对端并上报。
	if srv.Target() == harness.TargetOracle {
		if _, err := h.WaitFor(rtmpReportPath, 1, rtcDeadline); err == nil {
			t.Fatal("官方版流量行为发生变化")
		}
		return
	}
	checkRTCReports(t, h, ports)
}

// checkRTCReports 验证媒体连接而非信令连接的端口，两个播放器和一个推流者各自独立。
func checkRTCReports(t *testing.T, h *harness.HookServer, ports map[int]bool) {
	t.Helper()
	players := 0
	for _, e := range flowReports(t, h, 3) {
		if e.Schema != "rtc" || e.Protocol != "rtc" || e.Stream != "flow" || !strings.HasPrefix(e.Params, "app=live&stream=flow&session=") {
			t.Fatalf("RTC 流标识异常 %+v", e)
		}
		if *e.Player {
			if !ports[e.Port] || !net.ParseIP(e.IP).IsLoopback() || e.TotalBytes < rtcVideoMinBytes || *e.Duration > uint64(rtcDeadline/time.Second) {
				t.Fatal("WHEP 连接或流量不符", e, ports)
			}
			delete(ports, e.Port)
			players++
		} else if *e.Duration < 7 || *e.Duration > 15 {
			t.Fatal("WHIP 时长异常", *e.Duration)
		}
	}
	if players != 2 {
		t.Fatal("观众数", players)
	}
}

// TestFlowRTCDenied 确认 WHIP 和 WHEP 被拒绝时不会统计信令传输。
func TestFlowRTCDenied(t *testing.T) {
	srv, h := flowServer(t)
	denyFlow(h, flowPlayPath)
	denyFlow(h, whipPublish)
	for _, path := range []string{whipURL, whepURL} {
		code, body, location := whipRequest(t, srv.HTTPBaseURL()+path+"deny", whipOffer(t))
		if code != 406 || !strings.Contains(body, "denied") {
			t.Fatal(code, body, location)
		}
	}
	if _, err := h.WaitFor(rtmpReportPath, 1, rtmpQuiet); err == nil {
		t.Fatal("拒绝后仍然上报")
	}
}

// TestRTCFlowThreshold 用不带自动反馈和扩展的发送端精确控制解密后的 RTP 字节数。
func TestRTCFlowThreshold(t *testing.T) {
	srv, h := flowServer(t)
	if srv.Target() == harness.TargetOracle {
		t.Skip("固定官方版在清理 ICE 之后无法发送流量报告，见 TestFlowRTC")
	}
	rtmpApply(t, srv, "general.wait_add_track_ms", "0")
	cases := map[string]int{"under": flowKB - 1, "equal": flowKB, "over": flowKB + 1}
	for _, name := range []string{"under", "equal", "over"} {
		pc, track, loc := flowPublisher(t, srv, name)
		sendSizedRTP(t, track, cases[name])
		waitRecordSource(t, srv, name, "rtsp", true)
		if code, body, next := whipRequest(t, loc, ""); code != 200 || next != "" {
			t.Fatal(code, body)
		}
		if err := pc.Close(); err != nil {
			t.Fatal(err)
		}
		waitRecordSource(t, srv, name, "rtsp", false)
	}
	for _, e := range flowReports(t, h, 2) {
		if *e.Player || int(e.TotalBytes) != cases[e.Stream] {
			t.Fatal("WHIP 字节不符", e, cases)
		}
		delete(cases, e.Stream)
	}
}

// flowPublisher 通过 WHIP 创建真实本地 H264 媒体连接，等 DTLS 完成后才允许发送。
// 允许超长：从创建发送轨道到实际握手共用同一套连接，所有错误都由创建者回收。
func flowPublisher(t *testing.T, srv harness.Server, name string) (*pion.PeerConnection, *pion.TrackLocalStaticRTP, string) {
	t.Helper()
	var se pion.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	pc, err := pion.NewAPI(pion.WithSettingEngine(se), pion.WithInterceptorRegistry(&interceptor.Registry{})).NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pc.Close(); err != nil {
			t.Error(err)
		}
	})
	track, err := pion.NewTrackLocalStaticRTP(pion.RTPCodecCapability{MimeType: pion.MimeTypeH264, ClockRate: 90000}, "video", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pc.AddTrack(track); err != nil {
		t.Fatal(err)
	}
	// 本地 DTLS 连通时，服务端可能还没开始读 RTP。等同一传输上的数据通道双向握手后再一次发完五个包。
	dc, err := pc.CreateDataChannel("ready", nil)
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	dc.OnOpen(func() { close(ready) })
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	code, answer, loc := whipRequest(t, srv.HTTPBaseURL()+whipURL+name, offer.SDP)
	if code != 201 || loc == "" {
		t.Fatal(code, answer)
	}
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(rtcDeadline):
		t.Fatal("等待握手超时")
	}
	return pc, track, loc
}

// sendSizedRTP 发送配置、关键帧和预测帧，首个关键帧用填充字节补足目标长度，保证注册前已跨过待测边界。
func sendSizedRTP(t *testing.T, track *pion.TrackLocalStaticRTP, total int) {
	t.Helper()
	data := [][]byte{{0x67, 0x64, 0, 0x0c, 0xac, 0xd9, 0x41, 0x41, 0xfb, 1, 0x10, 0, 0, 3, 0, 0x10, 0, 0, 3, 1, 0xe0, 0xf1, 0x42, 0x99, 0x60}, {0x68, 0xeb, 0xe3, 0xcb, 0x22, 0xc0}, {0x65, 0x80, 0x80}, {0x41, 0x80, 0x80}, {0x41, 0x80, 0x81}}
	for _, payload := range data {
		total -= 12 + len(payload)
	}
	data[2] = append(data[2], bytes.Repeat([]byte{0x80}, total)...)
	for i, payload := range data {
		pkt := &rtp.Packet{Header: rtp.Header{Version: 2, Marker: true, SequenceNumber: uint16(i + 1), Timestamp: uint32(i * 3000)}, Payload: payload}
		if err := track.WriteRTP(pkt); err != nil {
			t.Fatal(err)
		}
	}
}

// decodeFlowRTC 逐帧解码收到的 H264，只有能还原关键帧与完整画面才算播放器收到媒体。
func decodeFlowRTC(t *testing.T, r rtcReceiver) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), rtcDeadline)
	defer cancel()
	select {
	case <-ctx.Done():
		t.Fatal("等待媒体超时")
	case tr := <-r.track:
		if err := tr.SetReadDeadline(time.Now().Add(rtcDeadline)); err != nil {
			t.Fatal(err)
		}
		raw, stamps := rtcVideo(t, tr)
		cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-f", "h264", "-show_entries", "frame=pict_type,width,height", "-of", "csv=p=0", "pipe:0")
		cmd.Stdin = bytes.NewReader(raw)
		out, err := cmd.CombinedOutput()
		if err != nil || strings.Count(string(out), "320,240,") != rtcFrames || !bytes.Contains(out, []byte("320,240,I")) {
			t.Fatalf("RTC 解码错误 %v %s", err, out)
		}
		t.Logf("H264 320x240 解码 %d 帧，帧间跨度 %d ms，%d 字节", len(stamps), stamps[len(stamps)-1]-stamps[0], len(raw))
	}
}
