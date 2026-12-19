package conformance

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
	"github.com/pion/interceptor"
	"github.com/pion/rtp/codecs"
	pion "github.com/pion/webrtc/v4"
)

const (
	// rtcFrames 取最近一组关键帧开始的连续 12 帧，避开末尾尚未发出的帧。
	rtcFrames = 12
	// rtcDeadline 留出 Docker 转发和 DTLS 握手的时间。
	rtcDeadline = 8 * time.Second
)

// rtcReceiver 保留独立的 ICE 会话和媒体通道，便于同时验证一个端口上的两路播放。
type rtcReceiver struct {
	pc    *pion.PeerConnection
	track chan *pion.TrackRemote
}

// rtcConnect 注册回调后再提交 SDP，避免遗漏最早到达的关键帧。
func rtcConnect(t *testing.T, c *harness.Case, options ...func(*pion.API)) rtcReceiver {
	t.Helper()
	pc, offer := rtcPeer(t, pion.MimeTypeH264, "", options...)
	r := rtcReceiver{pc, make(chan *pion.TrackRemote, 1)}
	pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { r.track <- tr })
	ans, err := rtcOffer(c.Server(), offer)
	if err != nil {
		t.Fatal(err)
	}
	sdp, ok := ans["sdp"].(string)
	if !ok {
		t.Fatal(ans)
	}
	rtcAnswerDoc(t, c, ans, false)
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: sdp}); err != nil {
		t.Fatal(err)
	}
	return r
}

// rtcCapture 只读经过 DTLS-SRTP 解密的 RTP。序号、时间戳起点与 SSRC 每次不同，检查连续性和相对时间。
func rtcCapture(t *testing.T, r rtcReceiver) *probe.Media {
	t.Helper()
	select {
	case tr := <-r.track:
		dtls := r.pc.GetReceivers()[0].Transport()
		if dtls.State() != pion.DTLSTransportStateConnected || dtls.ICETransport().State() != pion.ICETransportStateConnected || tr.Codec().MimeType != pion.MimeTypeH264 {
			t.Fatal("播放未连通", dtls.State(), dtls.ICETransport().State(), tr.Codec())
		}
		if err := tr.SetReadDeadline(time.Now().Add(rtcDeadline)); err != nil {
			t.Fatal(err)
		}
		raw, stamps := rtcVideo(t, tr)
		path := filepath.Join(t.TempDir(), "video.h264")
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		m, err := probe.Run(t.Context(), path, probe.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if len(m.Packets) != rtcFrames || len(m.Streams) != 1 || m.Streams[0].Width != 320 || m.Streams[0].Height != 240 || !m.Packets[0].Key {
			t.Fatal("视频不完整", m)
		}
		for i := range m.Packets {
			m.Packets[i].PTSMs = stamps[i]
			m.Packets[i].HasPTS = true
		}
		t.Logf("解密 %d 帧，%d 字节，SHA256 %x", len(stamps), len(raw), sha256.Sum256(raw))
		return m
	case <-time.After(rtcDeadline):
		t.Fatal("未收到媒体", r.pc.ConnectionState(), r.pc.ICEConnectionState())
		return nil
	}
}

// rtcVideo 把单 NAL、STAP-A 和 FU-A 还原成 Annex-B，样本每帧只有一个 VCL，官方版首帧与次帧共用时间戳且首帧没有 marker，按完整 VCL 计数。
func rtcVideo(t *testing.T, tr *pion.TrackRemote) ([]byte, []int64) {
	t.Helper()
	var dec codecs.H264Packet
	var raw []byte
	var stamps []int64
	var next uint16
	var start uint32
	for i := 0; len(stamps) < rtcFrames; i++ {
		p, _, err := tr.ReadRTP()
		if err != nil {
			t.Fatal(err)
		}
		if i > 0 && p.SequenceNumber != next {
			t.Fatal("RTP 序号不连续", next, p.SequenceNumber)
		}
		next = p.SequenceNumber + 1
		data, err := dec.Unmarshal(p.Payload)
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, data...)
		if len(data) > 4 && (data[4]&31 == 1 || data[4]&31 == 5) {
			if len(stamps) == 0 {
				start = p.Timestamp
			}
			stamps = append(stamps, int64(p.Timestamp-start)/90)
		}
	}
	return raw, stamps
}

// TestWebRTCPlay 用两个真实客户端同时接收同一条流，断开后再重连，逐帧对照实际媒体和官方金样。
func TestWebRTCPlay(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0"), hlsOverlay("rtc", "timeoutSec", "2"))
	rtcPublisher(t, c)
	rtpSend(t, rtpUDPConn(t, c.Server().Ports().RTCUDP), [][]byte{{0}, {0, 1, 2, 3}, {0x80, 0x60}}, false)
	a, b := rtcConnect(t, c), rtcConnect(t, c)
	rtcWaitReaders(t, c, 2)
	first := rtcCapture(t, a)
	if c.Server().Target() == harness.TargetGo {
		rtcCompareGolden(t, first)
	}
	for i, r := range []rtcReceiver{a, b, {}} {
		if i == 2 {
			r = rtcConnect(t, c)
		}
		m := first
		if i > 0 {
			m = rtcCapture(t, r)
		}
		if diff := mediadiff.Compare(first, m, mediadiff.Options{CompareSizes: true}); !diff.Equal() {
			t.Fatal(diff.String())
		}
		c.Doc(fmt.Sprintf("video-%d", i), func(harness.Server) (any, error) { return m, nil })
		if err := r.pc.Close(); err != nil {
			t.Fatal(err)
		}
	}
	rtcWaitReaders(t, c, 0)
}

// rtcWaitReaders 轮询实际观看人数，确认断线后不再占用媒体订阅。
func rtcWaitReaders(t *testing.T, c *harness.Case, want int) {
	t.Helper()
	deadline := time.Now().Add(rtcDeadline)
	for {
		info := rtpQuery(t, c, "getMediaInfo", hlsStreamKV("rtsp", "rtc18")...)
		if info["totalReaderCount"] == float64(want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("观看人数应为 %d，实际 %v", want, info)
		}
		<-time.After(rtpPollInterval)
	}
}

// TestWebRTCAudio 把固定的 G711A 音频和 H264 交织推入，核对服务端从真实源协商并解密得到的字节。
func TestWebRTCAudio(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"))
	data, err := os.ReadFile(filepath.Join("..", "testdata", "media", "h264_320x240_15.h264"))
	if err != nil {
		t.Fatal(err)
	}
	pkts, err := rtptest.PSRTP(rtptest.H264AccessUnits(data)[:rtpIngestUnits], rtptest.Options{
		SSRC: 0x1819, FPS: 15, Audio: &rtptest.Audio{Stream: mpegps.StreamG711A, FrameBytes: 160, IntervalMs: 20, Fill: 0xd5},
	})
	if err != nil {
		t.Fatal(err)
	}
	port := rtpOpen(c, "port", "0", "stream_id", "rtc18")
	rtpSend(t, rtpUDPConn(t, port), pkts, false)
	hlsWaitOnline(t, c, "rtsp", "rtc18", true)
	pc, offer := rtcPeer(t, "", pion.MimeTypePCMA)
	ch := make(chan *pion.TrackRemote, 1)
	pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { ch <- tr })
	ans, err := rtcOffer(c.Server(), offer)
	if err != nil {
		t.Fatal(err)
	}
	sdp, ok := ans["sdp"].(string)
	if !ok {
		t.Fatal(ans)
	}
	rtcAnswerDoc(t, c, ans, false)
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: sdp}); err != nil {
		t.Fatal(err)
	}
	select {
	case tr := <-ch:
		rtcAudioData(t, c, tr)
	case <-time.After(rtcDeadline):
		t.Fatal("未收到音频", pc.ConnectionState())
	}
}

// rtcAudioData 核对帧序和时钟，不把 SSRC、首包序号和时间戳起点写入金样。
func rtcAudioData(t *testing.T, c *harness.Case, tr *pion.TrackRemote) {
	t.Helper()
	if err := tr.SetReadDeadline(time.Now().Add(rtcDeadline)); err != nil {
		t.Fatal(err)
	}
	var stamp uint32
	var seq uint16
	for i := range 3 {
		pkt, _, err := tr.ReadRTP()
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			stamp = pkt.Timestamp
			seq = pkt.SequenceNumber
		}
		if pkt.SequenceNumber-seq != uint16(i) || tr.Codec().MimeType != pion.MimeTypePCMA {
			t.Fatal("音频收包异常")
		}
		c.Doc("audio", func(harness.Server) (any, error) {
			return map[string]any{"time": pkt.Timestamp - stamp, "payload": pkt.Payload}, nil
		})
	}
}

// rtcCompareGolden 把 Go 实收视频交给 mediadiff 与官方实收视频逐帧比较，保留比通用 JSON 差异更明确的帧号。
func rtcCompareGolden(t *testing.T, got *probe.Media) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(harness.ModuleRoot(t), "testdata", "golden", "conformance", "TestWebRTCPlay.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Observations []struct {
			Name  string
			Value json.RawMessage
		}
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	for _, item := range file.Observations {
		if item.Name != "video-0" {
			continue
		}
		var want probe.Media
		if err := json.Unmarshal(item.Value, &want); err != nil {
			t.Fatal(err)
		}
		if diff := mediadiff.Compare(&want, got, mediadiff.Options{CompareSizes: true}); !diff.Equal() {
			t.Fatal(diff.String())
		}
		return
	}
	t.Fatal("金样里缺少官方实收视频")
}

// TestWebRTCTimeout 禁用客户端 RTCP 定时报告但保持 ICE 在线，验证超时后服务端主动释放读者。
func TestWebRTCTimeout(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0"), hlsOverlay("rtc", "timeoutSec", "2"))
	rtcPublisher(t, c)
	r := rtcConnect(t, c, pion.WithInterceptorRegistry(&interceptor.Registry{}))
	rtcWaitReaders(t, c, 1)
	start := time.Now()
	rtcCapture(t, r)
	rtcWaitReaders(t, c, 0)
	if time.Since(start) < time.Second {
		t.Fatal("未等到超时就释放读者")
	}
}
