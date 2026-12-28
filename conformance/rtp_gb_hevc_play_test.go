package conformance

import (
	"bytes"
	"context"
	"encoding/base64"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

const (
	gbHEVCFrames = 50
	gbHEVCWait   = 18 * time.Second
)

// TestRTP_GBHEVCPlayback 对真实 H.265 PS 收流的 TCP、UDP 与三种音轨状态同时验证跨协议播放。
func TestRTP_GBHEVCPlayback(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, network := range []string{"tcp", "udp"} {
		for _, audio := range []string{"real", "mute", "none"} {
			t.Run(network+"/"+audio, func(t *testing.T) {
				gbHEVCPlayback(t, network, audio)
			})
		}
	}
}

// gbHEVCPlayback 复用实际 RTP 开端口、发送和查询过程，保证播放时来源完整且已登记。
func gbHEVCPlayback(t *testing.T, network, audio string) {
	t.Helper()
	mute := "1"
	if audio == "none" {
		mute = "0"
	}
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		{Section: "protocol", Key: "add_mute_audio", Value: mute},
		{Section: "hls", Key: "segDur", Value: "1"},
	}})
	res := shellAPI(t, srv, "openRtpServer", "stream_id", gbPlayStream, "port", "0", "tcp_mode", senderFlag(network == "tcp"))
	port, ok := res["port"].(float64)
	if !ok || port == 0 {
		t.Fatalf("打开国标端口失败 %v", res)
	}
	pkts := gbHEVCPackets(t, audio)
	stop := gbPush(t, network, int(port), pkts)
	defer stop()
	gbWaitSchemas(t, srv, "fmp4", "hls", "rtmp", "rtsp", "ts")
	urls := gbPlaybackURLs(srv)
	gbCheckHEVCSDP(t, srv, urls["rtsp"])
	gbHEVCPlayers(t, urls)
}

// gbHEVCPackets 保持真实视频不变，单独选择是否携带真实 AAC。
func gbHEVCPackets(t *testing.T, audio string) [][]byte {
	t.Helper()
	if audio == "real" {
		return gbPSPacketsCodec(t, "h265")
	}
	video, err := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-i", "../testdata/media/h265_aac_nob.mp4",
		"-an", "-c:v", "copy", "-bsf:v", "hevc_mp4toannexb", "-f", "hevc", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	pkts, err := rtptest.PSRTP(slices.Repeat(rtptest.H265AccessUnits(video), 12), rtptest.Options{
		FPS: 15, SSRC: 118, VideoStream: mpegps.StreamH265,
	})
	if err != nil {
		t.Fatal(err)
	}
	return pkts
}

// gbCheckHEVCSDP 从播放器入口检查视频段和三份配置；不依赖媒体列表宣称轨道已就绪。
func gbCheckHEVCSDP(t *testing.T, srv harness.Server, url string) {
	t.Helper()
	p, err := rtspwire.NewPlayer(harness.ServerAddr(srv, srv.Ports().RTSP), url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }() // 尽力清理：读完 SDP 立即关闭
	sdp, _, err := p.Describe()
	if err != nil {
		t.Errorf("DESCRIBE 失败 %v", err)
		return
	}
	for _, field := range []string{"m=video", "H265/90000"} {
		if !strings.Contains(sdp, field) {
			t.Errorf("H.265 SDP 缺少 %q：%s", field, sdp)
		}
	}
	for i, field := range []string{"sprop-vps", "sprop-sps", "sprop-pps"} {
		match := regexp.MustCompile(field + "=([^;\\s]+)").FindStringSubmatch(sdp)
		if len(match) != 2 {
			t.Errorf("H.265 SDP 缺少 %s：%s", field, sdp)
			continue
		}
		nal, err := base64.StdEncoding.DecodeString(match[1])
		if err != nil || len(nal) < 3 || nal[0]>>1&63 != byte(32+i) {
			t.Errorf("%s 参数集非法：%x %v", field, nal, err)
		}
	}
}

// gbHEVCPlayers 同一路源保持在线，同时让播放器实际解码五种入口，避免仅比较控制响应。
func gbHEVCPlayers(t *testing.T, urls map[string]string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), gbHEVCWait)
	defer cancel()
	var readers sync.WaitGroup
	for _, output := range []struct{ name, url, transport string }{
		{"rtsp/tcp", urls["rtsp"], "tcp"}, {"rtsp/udp", urls["rtsp"], "udp"},
		{"rtmp", urls["rtmp"], ""}, {"http-flv", urls["http-flv"], ""}, {"hls", urls["hls"], ""},
	} {
		readers.Go(func() { gbHEVCDecode(t, ctx, output.name, output.url, output.transport) })
	}
	readers.Wait()
}

// gbHEVCDecode 只计已经解码并生成校验值的视频帧；禁止解码错误被容忍为成功。
func gbHEVCDecode(t *testing.T, ctx context.Context, name, url, transport string) {
	t.Helper()
	args := []string{"-v", "error", "-xerror", "-err_detect", "explode"}
	if transport != "" {
		args = append(args, "-rtsp_transport", transport)
	}
	args = append(args, "-i", url, "-map", "0:v:0", "-frames:v", strconv.Itoa(gbHEVCFrames), "-f", "framecrc", "-")
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || stderr.Len() != 0 {
		t.Errorf("%s 解码失败: %v %s", name, err, stderr.String())
		return
	}
	frames := 0
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.HasPrefix(line, "0,") {
			frames++
		}
	}
	t.Logf("%s 实际解码 %d 帧", name, frames)
	if frames != gbHEVCFrames {
		t.Errorf("%s 解码 %d 帧，要求 %d", name, frames, gbHEVCFrames)
	}
}
