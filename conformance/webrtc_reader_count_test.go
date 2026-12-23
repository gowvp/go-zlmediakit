package conformance

import (
	"fmt"
	"testing"

	pion "github.com/pion/webrtc/v4"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestWebRTCReaderCount 验证 WebRTC 播放者在线时，getMediaInfo 的 readerCount 和 totalReaderCount 均与官方一致为 1；断开后恢复为 0。
// 允许超长：涵盖流上线、播放建立、计数校验、删除会话与清零校验完整生命周期。
func TestWebRTCReaderCount(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		{Section: "rtc", Key: "externIP", Value: "127.0.0.1"},
		{Section: "general", Key: "wait_add_track_ms", Value: "0"},
	}})
	streamName := "rtcreader163"

	// 发布 RTMP 基础音视频流
	pub := rtmpPublisher(t, srv, streamName)
	t.Cleanup(pub.Close)
	for _, batch := range []string{"meta", "config", "key", "audio"} {
		rtmpBatch(t, pub, batch)
	}

	q := []string{"schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", streamName}
	shellWaitFor(t, "流上线", func() bool {
		info := shellAPI(t, srv, "getMediaInfo", q...)
		return info["code"] == float64(0) && info["readerCount"] == float64(0) && info["totalReaderCount"] == float64(0)
	})

	// 建立 WHEP 播放客户端
	pc, offer := rtcPeer(t, pion.MimeTypeH264, "")
	t.Cleanup(func() {
		_ = pc.Close() // 尽力清理：释放 PeerConnection
	})

	whepURL := fmt.Sprintf("%s/index/api/whep?app=live&stream=%s", srv.HTTPBaseURL(), streamName)
	status, answer, loc := whipRequest(t, whepURL, offer)
	if status != 201 || loc == "" {
		t.Fatal("WHEP 协商失败", status)
	}
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}

	// 播放建立后，readerCount 与 totalReaderCount 必须都变为 1
	shellWaitFor(t, "WebRTC 播放者计入读者数", func() bool {
		info := shellAPI(t, srv, "getMediaInfo", q...)
		return info["readerCount"] == float64(1) && info["totalReaderCount"] == float64(1)
	})

	// 删除播放会话并断开连接
	whipRequest(t, loc, "")
	_ = pc.Close() // 尽力清理：释放 PeerConnection

	// 播放者断开后，读者数清零
	shellWaitFor(t, "WebRTC 播放者断开清零", func() bool {
		info := shellAPI(t, srv, "getMediaInfo", q...)
		return info["readerCount"] == float64(0) && info["totalReaderCount"] == float64(0)
	})
}

// TestWebRTCReaderCount_PeerCloseWithoutDelete 验证客户端直接关闭 PeerConnection 而不发送 DELETE 信令时，
// 服务端在连接断开后能够正常回收会话并将读者数清零。
// 允许超长：需要完整覆盖单方面断连与读者清零流程。
func TestWebRTCReaderCount_PeerCloseWithoutDelete(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		{Section: "rtc", Key: "externIP", Value: "127.0.0.1"},
		{Section: "general", Key: "wait_add_track_ms", Value: "0"},
	}})
	streamName := "rtcreader_close"

	pub := rtmpPublisher(t, srv, streamName)
	t.Cleanup(pub.Close)
	for _, batch := range []string{"meta", "config", "key", "audio"} {
		rtmpBatch(t, pub, batch)
	}

	q := []string{"schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", streamName}
	shellWaitFor(t, "流上线", func() bool {
		info := shellAPI(t, srv, "getMediaInfo", q...)
		return info["code"] == float64(0)
	})

	pc, offer := rtcPeer(t, pion.MimeTypeH264, "")
	whepURL := fmt.Sprintf("%s/index/api/whep?app=live&stream=%s", srv.HTTPBaseURL(), streamName)
	status, answer, loc := whipRequest(t, whepURL, offer)
	_ = loc // 尽力清理：单方面关闭测试无需 DELETE 位置
	if status != 201 {
		t.Fatal("WHEP 协商失败", status)
	}
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}

	shellWaitFor(t, "播放者计入读者数", func() bool {
		info := shellAPI(t, srv, "getMediaInfo", q...)
		return info["readerCount"] == float64(1) && info["totalReaderCount"] == float64(1)
	})

	// 不发 DELETE，直接关闭 PeerConnection
	_ = pc.Close() // 尽力清理：客户端单方面关闭连接

	// 验证在连接关闭后读者数最终归零
	shellWaitFor(t, "单方面关闭连接后读者数归零", func() bool {
		info := shellAPI(t, srv, "getMediaInfo", q...)
		return info["readerCount"] == float64(0) && info["totalReaderCount"] == float64(0)
	})
}
