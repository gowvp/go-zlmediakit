package conformance

import (
	"errors"
	"fmt"
	"net"
	"os/exec"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	pion "github.com/pion/webrtc/v4"
)

// TestWebRTCDelayedSlices 核对两切片间隔 30ms 的真实 RTSP 输入与经过 SRTP 解密的浏览器协议输出。
// 允许超长：需要按顺序启动独立服务、建立真实协议连接、注入延迟并核对所有输出时间戳。
func TestWebRTCDelayedSlices(t *testing.T) {
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	// 固定官方版低延迟模式每个 NAL 置 Marker（见 TestWebRTCPreviewSlices），此回归仅针对 Go 的改进行为。
	if target != harness.TargetGo {
		t.Skip("Go 低延迟多切片修复的独立进程回归")
	}
	harness.RequireFFmpeg(t)
	raw, err := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=blue:size=320x240:rate=15", "-frames:v", "1", "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-tune", "zerolatency", "-x264-params", "slices=2", "-f", "h264", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	var nals h264.AnnexB
	if err := nals.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	var vcl, conf [][]byte
	for _, n := range nals {
		k := n[0] & 31
		if k == 7 || k == 8 {
			conf = append(conf, n)
		}
		if k == 5 {
			vcl = append(vcl, n)
		}
	}
	if len(vcl) != 2 || len(conf) != 2 {
		t.Fatalf("need real 2 slices, got %d configs=%d", len(vcl), len(conf))
	}
	s := harness.StartServer(t, harness.StartOptions{Threads: 2, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtp", "lowLatency", "1"), hlsOverlay("rtsp", "lowLatency", "1"), hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0")}})
	addr := harness.ServerAddr(s, s.Ports().RTSP)
	p, err := rtspwire.NewPublisher(addr, fmt.Sprintf("rtsp://%s/rtp/rtc18", addr))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}()
	sdp := "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=Live\r\nt=0 0\r\na=control:*\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:trackID=0\r\n"
	if !p.Announce(sdp) || p.SetupAll(sdp) != 1 || !p.Record() {
		t.Fatal(p.Steps)
	}
	seq := uint16(1)
	send := func(n []byte, stamp uint32, m bool) {
		if len(n) > 1400 {
			t.Fatalf("packet too big %d", len(n))
		}
		if err := p.SendInterleaved(0, proxyDirectPacketBytes(96, 0x12345678, stamp, seq, m, n)); err != nil {
			t.Fatal(err)
		}
		seq++
	}
	for i := range uint32(3) {
		stamp := 9000 + i*6000
		for _, n := range conf {
			send(n, stamp, false)
		}
		send(vcl[0], stamp, false)
		send(vcl[1], stamp, true)
	}
	pc, offer := rtcPeer(t, pion.MimeTypeH264, "")
	tracks := make(chan *pion.TrackRemote, 1)
	connected := make(chan struct{}, 1)
	pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { tracks <- tr })
	pc.OnConnectionStateChange(func(s pion.PeerConnectionState) {
		if s == pion.PeerConnectionStateConnected {
			select {
			case connected <- struct{}{}:
			default:
			}
		}
	})
	ans, err := rtcOffer(s, offer)
	if err != nil {
		t.Fatal(err)
	}
	answer, ok := ans["sdp"].(string)
	if !ok {
		t.Fatal(ans)
	}
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-connected:
	case <-time.After(rtcDeadline):
		t.Fatal(pc.ConnectionState())
	}
	// 等待首组缓存送出，再注入按序到达但间隔较长的切片。
	var tr *pion.TrackRemote
	select {
	case tr = <-tracks:
	case <-time.After(rtcDeadline):
		t.Fatal("no startup track")
	}
	if err := tr.SetReadDeadline(time.Now().Add(rtcDeadline)); err != nil {
		t.Fatal(err)
	}
	for {
		pkt, _, err := tr.ReadRTP()
		if err != nil {
			t.Fatal(err)
		}
		if pkt.Marker {
			break
		}
	}
	markers := make(map[uint32]int)
	for i := range uint32(4) {
		stamp := 9000 + (i+3)*6000
		send(vcl[0], stamp, false)
		<-time.After(30 * time.Millisecond)
		send(vcl[1], stamp, true)
		<-time.After(30 * time.Millisecond)
	}
	if err := tr.SetReadDeadline(time.Now().Add(700 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	for {
		pkt, _, err := tr.ReadRTP()
		if err != nil {
			if e, ok := errors.AsType[net.Error](err); !ok || !e.Timeout() {
				t.Fatal(err)
			}
			break
		}
		if pkt.Marker {
			markers[pkt.Timestamp]++
			t.Logf("received marker timestamp=%d seq=%d", pkt.Timestamp, pkt.SequenceNumber)
		}
	}
	duplicate := 0
	for _, n := range markers {
		if n > 1 {
			duplicate++
		}
	}
	if duplicate > 0 {
		t.Errorf("%d timestamps have duplicate RTP markers: %v", duplicate, markers)
	} else if len(markers) != 4 {
		t.Fatalf("insufficient network evidence: %v", markers)
	}
}
