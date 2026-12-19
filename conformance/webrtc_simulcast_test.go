package conformance

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"
)

// layerFrameInterval 按固定测试素材的 15 fps 发送，每帧对应 6000 个 90 kHz 时钟刻度。
const layerFrameInterval = time.Second / 15

// rtcLayers 在同一视频发送器上协商三层，保证每路的真实 SSRC 都由 Pion 分配。
func rtcLayers(t *testing.T, pc *pion.PeerConnection) (*pion.RTPSender, []*pion.TrackLocalStaticRTP) {
	t.Helper()
	var sender *pion.RTPSender
	var tracks []*pion.TrackLocalStaticRTP
	for _, rid := range []string{"q", "h", "f"} {
		tr, err := pion.NewTrackLocalStaticRTP(pion.RTPCodecCapability{MimeType: pion.MimeTypeH264, ClockRate: 90000}, "video", "sim", pion.WithRTPStreamID(rid))
		if err != nil {
			t.Fatal(err)
		}
		if sender == nil {
			sender, err = pc.AddTrack(tr)
		} else {
			err = sender.AddEncoding(tr)
		}
		if err != nil {
			t.Fatal(err)
		}
		tracks = append(tracks, tr)
	}
	return sender, tracks
}

// rtcLayerSend 给每包附上协商出来的 MID 和 RID，验证实际扩展头能被解复用。
func rtcLayerSend(t *testing.T, sender *pion.RTPSender, tracks []*pion.TrackLocalStaticRTP) {
	t.Helper()
	var mid, rid uint8
	for _, ext := range sender.GetParameters().HeaderExtensions {
		switch ext.URI {
		case sdp.SDESMidURI:
			mid = uint8(ext.ID)
		case sdp.SDESRTPStreamIDURI:
			rid = uint8(ext.ID)
		}
	}
	if mid == 0 || rid == 0 {
		t.Fatal("未协商 MID/RID")
	}
	frames := rtcProbePackets(t, "h264_320x240_15.h264")
	pay := &codecs.H264Payloader{DisableStapA: true}
	var seq uint16
	clock := time.NewTicker(layerFrameInterval)
	defer clock.Stop()
	for i, frame := range frames {
		<-clock.C
		parts := pay.Payload(1100, frame.Data)
		for j, data := range parts {
			seq++
			for _, tr := range tracks {
				pkt := &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(i * 6000), Marker: j == len(parts)-1}, Payload: data}
				if err := pkt.SetExtension(mid, []byte("0")); err != nil {
					t.Fatal(err)
				}
				if err := pkt.SetExtension(rid, []byte(tr.RID())); err != nil {
					t.Fatal(err)
				}
				if err := tr.WriteRTP(pkt); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

// TestWebRTCSimulcast 使用一条 WHIP 会话推三层，按官方流名逐层验证媒体列表和实际播放。
// 允许超长：三条层名必须来自同一份协商，按顺序核对协商内容、登记和播放。
func TestWebRTCSimulcast(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0"), hlsOverlay("rtc", "timeoutSec", "30"))
	var se pion.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	pc, err := pion.NewAPI(pion.WithSettingEngine(se)).NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close() // 尽力清理：关闭本轮客户端
	sender, tracks := rtcLayers(t, pc)
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	code, answer, location := whipRequest(t, c.Server().HTTPBaseURL()+whipURL+"layers", rtcOrderExtmaps(offer.SDP))
	if code != http.StatusCreated || location == "" {
		t.Fatal(code, answer)
	}
	var lines []string
	for _, line := range strings.Split(answer, "\r\n") {
		if strings.HasPrefix(line, "a=rid:") || strings.HasPrefix(line, "a=simulcast:") {
			lines = append(lines, line)
		}
	}
	t.Log(lines)
	whipDoc(c, "协商", lines)
	if err = pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "Simulcast DTLS", func() bool { return pc.ConnectionState() == pion.PeerConnectionStateConnected })
	rtcLayerSend(t, sender, tracks)
	for _, tr := range tracks {
		name := "layers_" + tr.RID()
		shellWaitFor(t, name, func() bool { return streamOnline(c.Server(), name) })
		info := shellAPI(t, c.Server(), "getMediaInfo", "schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", name)
		list, ok := info["tracks"].([]any)
		if !ok || len(list) == 0 {
			t.Fatal(info)
		}
		var names []string
		for _, row := range list {
			names = append(names, fmt.Sprint(row.(map[string]any)["codec_id_name"]))
		}
		whipDoc(c, name, names)
		rtcLayerRead(t, c, name)
	}
}

// rtcLayerRead 按流名从真实 WHEP 收取十二个完整 VCL。官方回放可能缺少 SPS 和 PPS，额外检查 IDR 起始码。
func rtcLayerRead(t *testing.T, c *harness.Case, name string) []byte {
	t.Helper()
	pc, offer := rtcPeer(t, pion.MimeTypeH264, "")
	frames := make(chan *pion.TrackRemote, 1)
	pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { frames <- tr })
	code, answer, location := whipRequest(t, c.Server().HTTPBaseURL()+whepURL+name, offer)
	if code != http.StatusCreated || location == "" {
		t.Fatal(code, answer)
	}
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	select {
	case tr := <-frames:
		if err := tr.SetReadDeadline(time.Now().Add(rtcDeadline)); err != nil {
			t.Fatal(err)
		}
		raw, stamps := rtcVideo(t, tr)
		if len(stamps) != rtcFrames || !bytes.Contains(raw, []byte{0, 0, 0, 1, 0x65}) {
			t.Fatal("没有收到完整 IDR", name, len(raw))
		}
		whipDoc(c, "VCL-"+name, len(stamps))
		return raw
	case <-time.After(rtcDeadline):
		t.Fatal("没有收到视频", name)
		return nil
	}
}
