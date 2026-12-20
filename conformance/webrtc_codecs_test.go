package conformance

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/pion/rtp/codecs"
	pion "github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/ivfwriter"
)

const (
	// codecCaptureFrames 覆盖最长一秒的样片循环，即使中途接入也能等到下一组关键帧。
	codecCaptureFrames = 35
	// codecSendInterval 加快样片循环，RTP 时钟仍使用各编码的真实帧间隔。
	codecSendInterval = 10 * time.Millisecond
)

type rtcCodecCase struct {
	name, video, audio string
}

// rtcCodecCases 在直接发布和两个代理方向复用同一组单轨和双轨样片，确保方向之间可以直接对照。
func rtcCodecCases() []rtcCodecCase {
	return []rtcCodecCase{
		{"alaw", "", pion.MimeTypePCMA}, {"ulaw", "", pion.MimeTypePCMU}, {"hevc", pion.MimeTypeH265, ""},
		{"hevcA", pion.MimeTypeH265, pion.MimeTypePCMA}, {"hevcU", pion.MimeTypeH265, pion.MimeTypePCMU},
		{"vp8", pion.MimeTypeVP8, ""}, {"vp9", pion.MimeTypeVP9, ""}, {"av1", pion.MimeTypeAV1, ""},
	}
}

// TestWHIPUnsupported 只提供 G722，核对没有交集时拒绝整条发布且没有注册媒体源。
func TestWHIPUnsupported(t *testing.T) {
	s := codecServer(t)
	pc, err := pion.NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close() // 尽力清理：只保留协商结果
	codecTrack(t, pc, pion.MimeTypeG722)
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	code, body, loc := whipRequest(t, s.HTTPBaseURL()+whipURL+"unsupported", rtcOrderExtmaps(offer.SDP))
	if code != http.StatusNotAcceptable || body != "Assertion failed: (have_active_media, 必须确保最少有一个活跃的track), function checkValid, file /opt/media/ZLMediaKit/webrtc/Sdp.cpp, line 1393." || loc == "" {
		t.Fatal(code, body)
	}
	codecOnline(t, s, "unsupported", false)
}

// TestWHIPCodecs 每个媒体段只提供一种格式，避免对端悄悄改选 H264 或 Opus。
func TestWHIPCodecs(t *testing.T) {
	c := codecServer(t)
	for _, v := range rtcCodecCases() {
		t.Run(v.name, func(t *testing.T) {
			stop := v.publish(t, c)
			v.receive(t, c, v.name)
			stop()
		})
	}
}

// TestWebRTCProxyCodecs 分别读两个代理的新流名，排除原始源仍在线造成的误判。
func TestWebRTCProxyCodecs(t *testing.T) {
	c := codecServer(t)
	for _, v := range rtcCodecCases() {
		t.Run(v.name, func(t *testing.T) {
			stop := v.publish(t, c)
			for _, dir := range []string{"pull", "push"} {
				t.Run(dir, func(t *testing.T) { v.proxy(t, c, dir) })
			}
			stop()
		})
	}
}

// codecServer 用回环地址打通容器内代理和宿主机的真实 ICE 收发，关闭静音补轨以便检查实际轨数。
func codecServer(t *testing.T) harness.Server {
	harness.RequireFFmpeg(t)
	return harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("rtc", "tcpPort", "0"), hlsOverlay("protocol", "add_mute_audio", "0"), hlsOverlay("general", "wait_add_track_ms", "0")}})
}

// proxy 使用服务端分配的键移除代理，保留源端供另一个方向独立验证。
// 允许超长：代理的增删、回环地址切换和收包验证必须使用同一个真实连接。
func (v rtcCodecCase) proxy(t *testing.T, s harness.Server, dir string) {
	dst := v.name + dir
	base := fmt.Sprintf("webrtc://127.0.0.1:%d/live/", s.Ports().HTTP)
	api := "StreamProxy"
	params := []string{"stream", dst, "url", base + v.name}
	if dir == "push" {
		api = "StreamPusherProxy"
		params = []string{"schema", "rtsp", "stream", v.name, "dst_url", base + dst}
	}
	params = append(params, "vhost", "__defaultVhost__", "app", "live", "retry_count", "0")
	// 代理在容器内部建立 ICE，需要容器网卡地址。宿主机播放仍走映射后的回环地址。
	prev := shellSetConfig(t, s, map[string]string{"rtc.externIP": ""})
	restore := sync.OnceFunc(func() { shellSetConfig(t, s, prev) })
	defer restore()
	add := shellAPI(t, s, "add"+api, params...)
	data, ok := add["data"].(map[string]any)
	if !ok || add["code"] != float64(0) {
		t.Fatal(add)
	}
	key, ok := data["key"].(string)
	if !ok || key == "" {
		t.Fatal(add)
	}
	defer func() {
		del := shellAPI(t, s, "del"+api, "key", key)
		if data, ok := del["data"].(map[string]any); del["code"] != float64(0) || !ok || data["flag"] != true {
			t.Error(del)
		}
		again := shellAPI(t, s, "del"+api, "key", key)
		if data, ok := again["data"].(map[string]any); again["code"] != float64(0) || !ok || data["flag"] != false {
			t.Error(again)
		}
		// 官方拉流代理的键已经消失时 RTSP 仍可能在线超过 20 秒。Go 版还必须回收媒体源。
		if dir == "push" || s.Target() == harness.TargetGo {
			codecOnline(t, s, dst, false)
		}
	}()
	codecOnline(t, s, dst, true)
	restore()
	v.receive(t, s, dst)
}

// codecOnline 等待 RTSP 注册点变化，避免用某种输出协议的支持范围代替媒体状态。
func codecOnline(t *testing.T, c harness.Server, name string, want bool) {
	t.Helper()
	shellWaitFor(t, fmt.Sprintf("%s online=%t", name, want), func() bool {
		return shellAPI(t, c, "isMediaOnline", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", name)["online"] == want
	})
}

// publish 协商完再循环推送固定样片。先停发并收回发送协程，再验证 DELETE 后的注销。
// 允许超长：协商和发送共享同一条连接，所有失败分支都由测试清理回收。
func (v rtcCodecCase) publish(t *testing.T, c harness.Server) func() {
	t.Helper()
	var se pion.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	pc, err := pion.NewAPI(pion.WithSettingEngine(se)).NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pc.Close(); err != nil {
			t.Error(err)
		}
	})
	var sends []func(int) error
	for _, mime := range []string{v.video, v.audio} {
		if mime != "" {
			sends = append(sends, codecSender(t, pc, mime))
		}
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	loc := codecAnswer(t, pc, c.HTTPBaseURL()+whipURL+v.name, rtcOrderExtmaps(offer.SDP))
	shellWaitFor(t, "WHIP DTLS", func() bool { return pc.ConnectionState() == pion.PeerConnectionStateConnected })
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	for _, send := range sends {
		wg.Go(func() {
			tick := time.NewTicker(codecSendInterval)
			defer tick.Stop()
			for i := 0; ; i++ {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					if err := send(i); err != nil {
						t.Error(err)
						return
					}
				}
			}
		})
	}
	end := sync.OnceFunc(func() { cancel(); wg.Wait() })
	t.Cleanup(end)
	codecOnline(t, c, v.name, true)
	return func() {
		end()
		if status, body, next := whipRequest(t, loc, ""); status != http.StatusOK || next != "" {
			t.Fatal(status, body)
		}
		codecOnline(t, c, v.name, false)
	}
}

// codecSender 固定发端的唯一编码，并使用仓内样片的原始压缩帧交给 Pion 分片。
func codecSender(t *testing.T, pc *pion.PeerConnection, mime string) func(int) error {
	t.Helper()
	file := map[string]string{
		pion.MimeTypePCMA: "g711_alaw.wav", pion.MimeTypePCMU: "g711_ulaw.wav",
		pion.MimeTypeH265: "h265_640x360_25.h265", pion.MimeTypeVP8: "vp8_320x240_15.ivf",
		pion.MimeTypeVP9: "vp9_320x240_15.ivf", pion.MimeTypeAV1: "av1_320x240_10.ivf",
	}[mime]
	frames := rtcProbePackets(t, file)
	track := codecTrack(t, pc, mime)
	return func(i int) error {
		s := media.Sample{Data: frames[i%len(frames)].Data, Duration: time.Second / time.Duration(len(frames))}
		if track.Kind() == pion.RTPCodecTypeAudio {
			s.Data = frames[0].Data[:160]
			s.Duration = 20 * time.Millisecond
		}
		return track.WriteSample(s)
	}
}

// codecTrack 让 Pion 创建带真实 SSRC 的发送段，限制为目标编码以排除回退。
func codecTrack(t *testing.T, pc *pion.PeerConnection, mime string) *pion.TrackLocalStaticSample {
	t.Helper()
	kind := pion.RTPCodecTypeVideo
	if strings.HasPrefix(mime, "audio/") {
		kind = pion.RTPCodecTypeAudio
	}
	tr, err := pc.AddTransceiverFromKind(kind, pion.RTPTransceiverInit{Direction: pion.RTPTransceiverDirectionSendonly})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range tr.Sender().GetParameters().Codecs {
		if !strings.EqualFold(mime, p.MimeType) {
			continue
		}
		if err = tr.SetCodecPreferences([]pion.RTPCodecParameters{p}); err != nil {
			t.Fatal(err)
		}
		track, err := pion.NewTrackLocalStaticSample(p.RTPCodecCapability, kind.String(), "sample")
		if err != nil {
			t.Fatal(err)
		}
		if err = tr.Sender().ReplaceTrack(track); err != nil {
			t.Fatal(err)
		}
		return track
	}
	t.Fatal("未注册", mime)
	return nil
}

// codecAnswer 拒绝只返回 SDP 却禁用目标轨道的应答，Location 供原会话清理使用。
func codecAnswer(t *testing.T, pc *pion.PeerConnection, url, offer string) string {
	t.Helper()
	code, answer, loc := whipRequest(t, url, offer)
	if code != http.StatusCreated || loc == "" || strings.Contains(answer, "a=inactive") {
		t.Fatal(code, answer)
	}
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	return loc
}

// receive 只从目标名接收实际的 SRTP 数据，音视频逐一核对编码和解码结果。
func (v rtcCodecCase) receive(t *testing.T, c harness.Server, name string) {
	t.Helper()
	pc, offer := rtcPeer(t, v.video, v.audio)
	ch := make(chan *pion.TrackRemote, 2)
	pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { ch <- tr })
	location := codecAnswer(t, pc, c.HTTPBaseURL()+whepURL+name, offer)
	defer func() {
		if status, body, next := whipRequest(t, location, ""); status != http.StatusOK || next != "" {
			t.Error(status, body)
		}
	}()
	want := map[string]bool{v.video: true, v.audio: true}
	delete(want, "")
	for len(want) != 0 {
		select {
		case tr := <-ch:
			mime := tr.Codec().MimeType
			if !want[mime] {
				t.Fatal("未协商", mime)
			}
			delete(want, mime)
			codecDecode(t, tr)
		case <-time.After(rtcDeadline):
			t.Fatal("未收到 RTP", want)
		}
	}
}

// codecDecode 将接收端的真实 RTP 重组为裸流或 IVF，再由 ffprobe 解码并检查有效帧和参数。
// 允许超长：各格式共用一套带总时限的读取循环和解码断言。
func codecDecode(t *testing.T, tr *pion.TrackRemote) {
	t.Helper()
	if err := tr.SetReadDeadline(time.Now().Add(rtcDeadline)); err != nil {
		t.Fatal(err)
	}
	mime := tr.Codec().MimeType
	var buf bytes.Buffer
	var hevc codecs.H265Depacketizer
	var ivf *ivfwriter.IVFWriter
	format, want := "ivf", "320,240"
	switch mime {
	case pion.MimeTypePCMA:
		format, want = "alaw", "8000,1"
	case pion.MimeTypePCMU:
		format, want = "mulaw", "8000,1"
	case pion.MimeTypeH265:
		format, want = "hevc", "640,360"
	default:
		var err error
		ivf, err = ivfwriter.NewWith(&buf, ivfwriter.WithCodec(mime), ivfwriter.WithWidthAndHeight(320, 240))
		if err != nil {
			t.Fatal(err)
		}
	}
	var start, last uint32
	frames := 0
	for i := 0; i < rtcPacketLimit && frames < codecCaptureFrames; i++ {
		pkt, _, err := tr.ReadRTP()
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			start = pkt.Timestamp
		}
		last = pkt.Timestamp
		switch {
		case ivf != nil:
			if err := ivf.WriteRTP(pkt); err != nil {
				t.Fatal(err)
			}
		case format == "hevc":
			data, err := hevc.Unmarshal(pkt.Payload)
			if err != nil {
				t.Fatal(err)
			}
			buf.Write(data)
		default:
			buf.Write(pkt.Payload)
		}
		if pkt.Marker || tr.Kind() == pion.RTPCodecTypeAudio {
			frames++
		}
	}
	if ivf != nil {
		if err := ivf.Close(); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"-v", "error", "-f", format}
	if tr.Kind() == pion.RTPCodecTypeAudio {
		// G711 裸流没有文件头，解码时从真实协商结果取时钟，另比对收发两端样本。
		args = append(args, "-ar", strconv.Itoa(int(tr.Codec().ClockRate)))
		sample := rtcProbePackets(t, "g711_"+strings.TrimPrefix(format, "m")+".wav")[0].Data[:160]
		if !bytes.Contains(buf.Bytes(), bytes.Repeat(sample, 2)) {
			t.Fatal("G711 负载不匹配")
		}
	}
	args = append(args, "-i", "pipe:0", "-show_frames", "-show_entries", "frame=width,height,channels", "-of", "csv=p=0")
	cmd := exec.CommandContext(t.Context(), "ffprobe", args...)
	cmd.Stdin = &buf
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err, mime)
	}
	n := 0
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if tr.Kind() == pion.RTPCodecTypeAudio {
			line = strconv.Itoa(int(tr.Codec().ClockRate)) + "," + line
		}
		if line == want || strings.HasPrefix(line, want+",") {
			n++
		}
	}
	if n < 2 || last == start {
		t.Fatalf("%s 解码得到 %q，预期 %s 且至少两帧", mime, out, want)
	}
	t.Logf("%s 收包跨度 %.3fs 解码 %d 帧 %s", mime, float64(last-start)/float64(tr.Codec().ClockRate), n, want)
}
