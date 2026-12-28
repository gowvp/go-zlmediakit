package conformance

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/flv"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
	"slices"
)

const hwHEVCFile = "../testdata/media/h265_videotoolbox_nob.mp4"

// TestHEVCPlaybackSources 同时覆盖普通 RTSP、RTMP 输入和国标输入，使用真实硬编及软件编码样片。
func TestHEVCPlaybackSources(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, sample := range []struct{ name, path string }{
		{"hardware", hwHEVCFile}, {"software", "../testdata/media/h265_aac_nob.mp4"},
	} {
		for _, input := range []string{"rtsp", "rtmp", "gb"} {
			t.Run(sample.name+"/"+input, func(t *testing.T) {
				srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
					{Section: "hls", Key: "segDur", Value: "1"},
				}})
				urls := hevcPublishSample(t, srv, input, sample.path)
				gbCheckHEVCSDP(t, srv, urls["rtsp"])
				gbHEVCPlayers(t, urls)
				hevcCheckFLVWire(t, urls["http-flv"], true)
			})
		}
	}
}

// hevcPublishSample 保持同一固定码流，选择真实的推流入口并等待输出注册。
func hevcPublishSample(t *testing.T, srv harness.Server, input, sample string) map[string]string {
	t.Helper()
	if input == "gb" {
		return hevcPublishGB(t, srv, sample)
	}
	path := "/live/hevc"
	rtspURL := "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + path
	rtmpURL := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + path
	args := []string{"-v", "error", "-re", "-stream_loop", "-1", "-i", sample, "-an", "-c:v", "copy"}
	if input == "rtsp" {
		args = append(args, "-f", "rtsp", "-rtsp_transport", "tcp", rtspURL)
	} else {
		args = append(args, "-f", "flv", rtmpURL)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		if err := cmd.Wait(); err == nil || stderr.Len() != 0 {
			t.Errorf("HEVC 推流提前退出 %v %s", err, stderr.String())
		}
	})
	for _, schema := range []string{"rtsp", "rtmp", "hls"} {
		shellWaitFor(t, schema+" 注册", func() bool { return cameraOnline(t, srv, "hevc", schema) })
	}
	http := srv.HTTPBaseURL() + path
	return map[string]string{"rtsp": rtspURL, "rtmp": rtmpURL, "http-flv": http + ".live.flv", "hls": http + "/hls.m3u8"}
}

// hevcPublishGB 将相同视频样片复制封装成 PS/RTP，不使用重新编码或转码。
func hevcPublishGB(t *testing.T, srv harness.Server, sample string) map[string]string {
	t.Helper()
	video, err := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-i", sample, "-an", "-c:v", "copy", "-bsf:v", "hevc_mp4toannexb", "-f", "hevc", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	pkts, err := rtptest.PSRTP(slices.Repeat(rtptest.H265AccessUnits(video), 12), rtptest.Options{
		FPS: 15, SSRC: 118, VideoStream: mpegps.StreamH265,
	})
	if err != nil {
		t.Fatal(err)
	}
	res := shellAPI(t, srv, "openRtpServer", "stream_id", gbPlayStream, "port", "0", "tcp_mode", "1")
	port, ok := res["port"].(float64)
	if !ok || port == 0 {
		t.Fatalf("国标端口失败 %v", res)
	}
	t.Cleanup(gbPush(t, "tcp", int(port), pkts))
	gbWaitSchemas(t, srv, "fmp4", "hls", "rtmp", "rtsp", "ts")
	return gbPlaybackURLs(srv)
}

// TestHEVCLegacyWire 检查传统 codec 12 真实 HTTP-FLV 与 RTMP 输出的 NAL 数据。
// 旧播放器未必支持 codec 12，用独立的裸 HEVC 解码证明封装的数据完整，不假称播放器兼容。
func TestHEVCLegacyWire(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		{Section: "rtmp", Key: "enhanced", Value: "0"},
		{Section: "hls", Key: "segDur", Value: "1"},
	}})
	urls := hevcPublishSample(t, srv, "gb", hwHEVCFile)
	hevcCheckFLVWire(t, urls["http-flv"], false)
	hevcCheckRTMPWire(t, srv, "rtp", gbPlayStream, false)
}

// hevcWireVideo 从实际网络视频包解析配置记录，检查每份 NAL 长度并恢复 Annex-B 数据。
type hevcWireVideo struct {
	annexB []byte
	config bool
	frames int
}

// appendPacket 只接受所选的 H.265 封装格式并重建完整原始码流。
func (v *hevcWireVideo) appendPacket(payload []byte, enhanced bool) error {
	if len(payload) < 5 {
		return fmt.Errorf("视频包短 %d", len(payload))
	}
	header, body := payload[0], payload[5:]
	seq, frame := false, false
	if enhanced {
		if header>>7 != 1 || string(payload[1:5]) != "hvc1" {
			return fmt.Errorf("缺少 Enhanced hvc1 标识: %x", payload[:5])
		}
		seq, frame = header&15 == 0, header&15 == 1 || header&15 == 3
		if header&15 == 1 {
			if len(body) < 3 {
				return io.ErrUnexpectedEOF
			}
			body = body[3:]
		}
	} else {
		if header>>7 != 0 || header&15 != 12 {
			return fmt.Errorf("缺少 legacy codec 12 标识: %x", payload[:5])
		}
		seq, frame = payload[1] == 0, payload[1] == 1
	}
	if seq {
		return v.appendConfig(body)
	}
	if frame {
		return v.appendFrame(body)
	}
	return nil
}

// appendConfig 需要完整三份参数集；只有配置后才开始计真实帧。
func (v *hevcWireVideo) appendConfig(body []byte) error {
	vps, sps, pps := media.ParseHVCC(body)
	for i, nal := range [][]byte{vps, sps, pps} {
		if len(nal) < 3 || nal[0]>>1&63 != byte(32+i) {
			return fmt.Errorf("hvcC 缺少配置 NAL %d", 32+i)
		}
		v.annexB = append(v.annexB, 0, 0, 0, 1)
		v.annexB = append(v.annexB, nal...)
	}
	v.config = true
	return nil
}

// appendFrame 每份长度前缀需要完整，通过之后才交给真实 HEVC 解码器。
func (v *hevcWireVideo) appendFrame(body []byte) error {
	if !v.config {
		return errors.New("收到视频前没有 hvcC")
	}
	for len(body) > 0 {
		if len(body) < 4 {
			return io.ErrUnexpectedEOF
		}
		n := int(binary.BigEndian.Uint32(body))
		body = body[4:]
		if n < 2 || n > len(body) {
			return fmt.Errorf("无效 NAL 长度 %d/%d", n, len(body))
		}
		v.annexB = append(v.annexB, 0, 0, 0, 1)
		v.annexB = append(v.annexB, body[:n]...)
		body = body[n:]
	}
	v.frames++
	return nil
}

// hevcCheckFLVWire 从 HTTP 实时响应读取完整 FLV 标签，再解码网络上的真实视频数据。
func hevcCheckFLVWire(t *testing.T, url string, enhanced bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), gbHEVCWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // 尽力清理：采样结束后立即断开
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("FLV HTTP %d", resp.StatusCode)
	}
	done := errors.New("采样结束")
	var video hevcWireVideo
	err = flv.ParseStream(io.LimitReader(resp.Body, flvSampleLimit), func(p *rtmp.Packet) error {
		if p.Type == rtmp.TypeVideo {
			if err := video.appendPacket(p.PayloadBytes(), enhanced); err != nil {
				return err
			}
			if video.frames >= gbHEVCFrames {
				return done
			}
		}
		return nil
	})
	if !errors.Is(err, done) {
		t.Fatalf("FLV 视频采样失败 %v", err)
	}
	hevcDecodeWire(t, "HTTP-FLV", video, enhanced)
}

// hevcCheckRTMPWire 用独立协议客户端取 RTMP 原始视频消息，不依赖 FLV 解复用器对扩展编码的支持。
func hevcCheckRTMPWire(t *testing.T, srv harness.Server, app, stream string, enhanced bool) {
	t.Helper()
	s, err := w.Dial(harness.ServerAddr(srv, srv.Ports().RTMP))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.HandshakeSimple()
	s.Connect(app)
	s.Drain("connect")
	s.SendCmd(0, w.CreateStreamCmd(2))
	s.Drain("create")
	s.SendCmd(w.MediaStream, w.PlayCmd(3, stream))
	var video hevcWireVideo
	var sampleErr error
	s.Drain("play", w.MaxWait(gbHEVCWait), w.Quiet(gbHEVCWait), w.StopAfter(func(m w.Message) bool {
		if video.frames >= gbHEVCFrames || sampleErr != nil {
			return true
		}
		if m.Type == w.TypeVideo {
			sampleErr = video.appendPacket(m.Payload, enhanced)
		}
		return sampleErr != nil || video.frames >= gbHEVCFrames
	}))
	if s.Err() != nil || sampleErr != nil {
		t.Fatalf("RTMP 视频采样失败 %v %v", s.Err(), sampleErr)
	}
	hevcDecodeWire(t, "RTMP", video, enhanced)
}

// hevcDecodeWire 用真实解码帧数检查收到的媒体，而不是以收到 50 个标签作为成功。
func hevcDecodeWire(t *testing.T, name string, video hevcWireVideo, enhanced bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), gbHEVCWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-xerror", "-err_detect", "explode", "-f", "hevc", "-i", "-", "-f", "framecrc", "-")
	cmd.Stdin = bytes.NewReader(video.annexB)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s 裸流解码失败 %v", name, err)
	}
	frames := 0
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.HasPrefix(line, "0,") {
			frames++
		}
	}
	t.Logf("%s enhanced=%t 配置有效，解码 %d 帧", name, enhanced, frames)
	if frames < gbHEVCFrames {
		t.Errorf("%s 实解 %d 帧，要求 %d", name, frames, gbHEVCFrames)
	}
}
