package conformance

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	pion "github.com/pion/webrtc/v4"
)

// adjacentSSRC 让常驻 RTP 收到的流可以按 SSRC 的八位十六进制名称直接播放。
const adjacentSSRC = 0x178A

// TestAdjacentPorts 从常驻 RTP 送入 H.264，再从紧邻的 RTC 端口取回同一条流，排除只监听却不收包的情况。
func TestAdjacentPorts(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "向常驻 RTP 端口推流并通过 WHEP 播放",
		Start: harness.StartOptions{AdjacentRTC: true, ExtraOverlays: []harness.ConfigOverlay{
			hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("rtc", "tcpPort", "0"),
			hlsOverlay("general", "wait_add_track_ms", "0"),
		}}})
	ports := c.Server().Ports()
	stream := fmt.Sprintf("%08X", adjacentSSRC)
	rtpSend(t, rtpUDPConn(t, ports.RTPProxy), rtpPackets(t, adjacentSSRC), false)
	hlsWaitOnline(t, c, "rtsp", stream, true)
	pc, offer := rtcPeer(t, pion.MimeTypeH264, "")
	tracks := make(chan *pion.TrackRemote, 1)
	pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { tracks <- tr })
	codecAnswer(t, pc, c.Server().HTTPBaseURL()+"/index/api/whep?app=rtp&stream="+stream, offer)
	select {
	case tr := <-tracks:
		pair, err := pc.GetReceivers()[0].Transport().ICETransport().GetSelectedCandidatePair()
		if err != nil || pair == nil || pair.Remote == nil || pair.Remote.Protocol != pion.ICEProtocolUDP || int(pair.Remote.Port) != ports.RTPProxy+1 {
			t.Fatalf("RTP %d 未通过相邻 UDP 端口播放，ICE %v，错误 %v", ports.RTPProxy, pair, err)
		}
		t.Logf("RTP %d，WebRTC UDP %d", ports.RTPProxy, pair.Remote.Port)
		whipDoc(c, "H264", adjacentVideo(t, tr))
	case <-time.After(rtcDeadline):
		t.Fatal("相邻 UDP 端口没有返回媒体")
	}
}

// adjacentVideo 让 ffprobe 解码收到的每一帧，只记录分辨率和有效帧数，随机端口已通过真实 ICE 对单独核对。
func adjacentVideo(t *testing.T, tr *pion.TrackRemote) string {
	t.Helper()
	if err := tr.SetReadDeadline(time.Now().Add(rtcDeadline)); err != nil {
		t.Fatal(err)
	}
	raw, stamps := rtcVideo(t, tr)
	cmd := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-f", "h264", "-count_frames",
		"-show_entries", "stream=width,height,nb_read_frames", "-of", "csv=p=0", "pipe:0")
	cmd.Stdin = bytes.NewReader(raw)
	out, err := cmd.CombinedOutput()
	got := strings.TrimSpace(string(out))
	if err != nil || got != fmt.Sprintf("320,240,%d", rtcFrames) || stamps[len(stamps)-1] <= stamps[0] {
		t.Fatalf("解码结果 %q，时间戳 %v，错误 %v", got, stamps, err)
	}
	t.Logf("解码宽、高、帧数 %s，跨度 %d ms", got, stamps[len(stamps)-1]-stamps[0])
	return got
}
