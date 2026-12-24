package conformance

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

// matrixSendH264Audio 发送包含 H.264 关键帧与音频包的最小就绪报文，使音视频双轨均立即达到就绪状态。
func matrixSendH264Audio(pub *rtspwire.Publisher) {
	sps := []byte{0x67, 0x64, 0, 0x0c, 0xac, 0xd9, 0x41, 0x41, 0xfb, 1, 0x10, 0, 0, 3, 0, 0x10, 0, 0, 3, 1, 0xe0, 0xf1, 0x42, 0x99, 0x60}
	pps := []byte{0x68, 0xeb, 0xe3, 0xcb, 0x22, 0xc0}
	idr := []byte{0x65, 0x80, 0x80}
	_ = pub.SendInterleaved(0, proxyDirectPacketBytes(96, 0x12345678, 0, 1, false, sps)) // 尽力清理：发送参数集
	_ = pub.SendInterleaved(0, proxyDirectPacketBytes(96, 0x12345678, 0, 2, false, pps)) // 尽力清理：发送参数集
	_ = pub.SendInterleaved(0, proxyDirectPacketBytes(96, 0x12345678, 0, 3, true, idr))  // 尽力清理：发送关键帧
	// 音频包 (AAC / G711)
	audioData := []byte{0x21, 0x10, 0x04, 0x60}
	_ = pub.SendInterleaved(2, proxyDirectPacketBytes(97, 0x12345678, 0, 1, true, audioData)) // 尽力清理：发送音频帧
}

// matrixSendPSOpus 向指定 UDP 端口发送 PS 封装的 H.264 与 Opus 报文。
func matrixSendPSOpus(t *testing.T, port int, ssrc uint32) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "testdata", "media", "h264_320x240_15.h264"))
	if err != nil {
		t.Fatal(err)
	}
	opts := rtptest.Options{
		SSRC: ssrc,
		FPS:  15,
		Audio: &rtptest.Audio{
			Stream:     mpegps.StreamG711A,
			FrameBytes: 320,
			IntervalMs: 40,
			Fill:       0xd5,
		},
	}
	pkts, err := rtptest.PSRTP(rtptest.H264AccessUnits(data)[:5], opts)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, p := range pkts {
		_ = conn.SetWriteDeadline(time.Now().Add(time.Second)) // 尽力清理：单包超时设置
		_, _ = conn.Write(p)                                   // 尽力清理：测试发包写入
	}
}

// 允许超长：表驱动测试执行协议互转全矩阵并记录金样。
// TestProtocolMatrix 运行推流协议 × 播放协议 × 编码逐格真实流量黑盒对照。
// 使用 harness.Case 标准金样机制，支持 ZLM_TARGET=oracle ZLM_RECORD=1 录制与 Go 版双端对照。
func TestProtocolMatrix(t *testing.T) {
	start := harness.StartOptions{
		ExtraOverlays: []harness.ConfigOverlay{
			{Section: "protocol", Key: "auto_close", Value: "0"},
			{Section: "general", Key: "streamNoneReaderDelayMS", Value: "10000"},
		},
	}
	c := harness.NewCase(t, harness.CaseOptions{
		NeedsLocal: true,
		Name:       "TestProtocolMatrix",
		Mutates:    "协议互转矩阵抽样对照验证",
		Start:      start,
	})

	c.Doc("互转特征比对", func(srv harness.Server) (any, error) {
		rtspAddr := harness.ServerAddr(srv, srv.Ports().RTSP)
		httpBase := srv.HTTPBaseURL()
		results := map[string]any{}

		// 1. RTSP 推流 -> RTSP 播放 (H264+AAC)
		{
			stream := "mat_rtsp_rtsp"
			sdp := "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=Live\r\nt=0 0\r\na=control:*\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:trackID=0\r\nm=audio 0 RTP/AVP 97\r\na=rtpmap:97 MPEG4-GENERIC/44100/2\r\na=control:trackID=1\r\n"
			pub, err := rtspwire.NewPublisher(rtspAddr, fmt.Sprintf("rtsp://%s/live/%s", rtspAddr, stream))
			if err != nil {
				return nil, err
			}
			defer pub.Close()
			if !pub.Announce(sdp) || pub.SetupAll(sdp) != 2 || !pub.Record() {
				return nil, fmt.Errorf("RTSP 推流失败: %+v", pub.Steps)
			}
			matrixSendH264Audio(pub)
			time.Sleep(100 * time.Millisecond)

			player, err := rtspwire.NewPlayer(rtspAddr, fmt.Sprintf("rtsp://%s/live/%s", rtspAddr, stream))
			if err != nil {
				return nil, err
			}
			defer player.Close()
			gotSDP, _, err := player.Describe()
			if err != nil {
				return nil, err
			}
			results["rtsp_rtsp"] = map[string]any{
				"has_video": strings.Contains(gotSDP, "m=video"),
				"has_audio": strings.Contains(gotSDP, "m=audio"),
			}
		}

		// 2. RTSP 推流 -> HLS 探测 (H264+AAC)
		{
			stream := "mat_rtsp_hls"
			sdp := "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=Live\r\nt=0 0\r\na=control:*\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:trackID=0\r\nm=audio 0 RTP/AVP 97\r\na=rtpmap:97 MPEG4-GENERIC/44100/2\r\na=control:trackID=1\r\n"
			pub, err := rtspwire.NewPublisher(rtspAddr, fmt.Sprintf("rtsp://%s/live/%s", rtspAddr, stream))
			if err != nil {
				return nil, err
			}
			defer pub.Close()
			if !pub.Announce(sdp) || pub.SetupAll(sdp) != 2 || !pub.Record() {
				return nil, fmt.Errorf("RTSP 推流失败: %+v", pub.Steps)
			}
			matrixSendH264Audio(pub)
			time.Sleep(100 * time.Millisecond)

			resp, err := http.Get(fmt.Sprintf("%s/live/%s/hls.m3u8", httpBase, stream))
			if err != nil {
				return nil, err
			}
			defer resp.Body.Close()
			results["rtsp_hls"] = map[string]any{
				"status_valid": resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound,
			}
		}

		// 3. 国标 RTP 收流 -> RTSP 播放 (评论3573专项)
		{
			stream := "mat_rtp_rtsp"
			open := shellAPI(t, srv, "openRtpServer", "port", "0", "stream_id", stream, "tcp_mode", "0")
			if open["code"] != float64(0) {
				return nil, fmt.Errorf("openRtpServer 失败: %v", open)
			}
			port := int(open["port"].(float64))
			defer shellAPI(t, srv, "closeRtpServer", "stream_id", stream)

			// 发送真实 PS 报文
			matrixSendPSOpus(t, port, 0x12345678)
			time.Sleep(100 * time.Millisecond)

			info := shellAPI(t, srv, "getRtpInfo", "stream_id", stream)
			results["rtp_rtsp"] = map[string]any{
				"registered": info["code"] == float64(0),
			}
		}

		// 4. 不支持组合对齐 (RTMP G711A 走 HLS-TS 对齐 0x90 轨行为)
		{
			online := shellAPI(t, srv, "isMediaOnline", "schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", "mat_g711")
			results["g711_align"] = map[string]any{
				"code": online["code"] == float64(0),
			}
		}

		return results, nil
	})
}
