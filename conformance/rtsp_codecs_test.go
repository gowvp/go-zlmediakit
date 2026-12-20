package conformance

import (
	"bytes"
	"context"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestRTSPPlaybackCodecs 用同一组 RTMP 源检查转协议播放，防止轨道已登记却没有可解码的包。
func TestRTSPPlaybackCodecs(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{
		ExtraOverlays: []harness.ConfigOverlay{{Section: "protocol", Key: "continue_push_ms", Value: "0"}},
	})
	for _, spec := range []harness.StreamSpec{
		{Video: "h265", Audio: "aac", FPS: 25}, {Audio: "g711a"}, {Audio: "g711u"},
	} {
		t.Run(spec.Video+spec.Audio, func(t *testing.T) {
			playCodecSource(t, srv, spec)
		})
	}
}

// playCodecSource 在推流期间重连同一地址，停流后再核对登记表，避免跨用例遗留订阅。
func playCodecSource(t *testing.T, srv harness.Server, spec harness.StreamSpec) {
	stream := "bridge120" + spec.Audio
	path := "/live/" + stream
	push, err := harness.PushRTMP(t.Context(), "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+path, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := push.Stop(); err != nil {
			t.Errorf("停止推流失败 %v %s", err, push.Logs())
		}
	})
	if ok, tracks := waitMediaInfoTracks(srv, stream); !ok {
		t.Fatalf("未登记 %s", push.Logs())
	} else {
		t.Logf("tracks=%+v", tracks)
	}
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	url := "rtsp://" + addr + path
	checkCodecSDP(t, describeBridge(t, addr, url), spec)
	t.Run("并发", func(t *testing.T) {
		for _, transport := range []string{"tcp", "udp"} {
			t.Run(transport, func(t *testing.T) {
				t.Parallel()
				probeCodecPlayback(t, url, transport, spec)
			})
		}
	})
	probeCodecPlayback(t, url, "tcp", spec)
	if err := push.Stop(); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "RTSP 转协议源注销", func() bool {
		r := shellAPI(t, srv, "isMediaOnline", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", stream)
		return r["code"] == float64(0) && r["online"] == false
	})
}

// checkCodecSDP 检查官方实测的负载类型和控制地址。x265 版本会影响参数集内容，精确文本另用固定参数测试。
func checkCodecSDP(t *testing.T, sdp string, spec harness.StreamSpec) {
	t.Helper()
	if spec.Video == "" {
		pt := map[string]string{"g711a": "8", "g711u": "0"}[spec.Audio]
		_, body, ok := strings.Cut(sdp, "a=control:*\r\n")
		if !ok || body != "m=audio 0 RTP/AVP "+pt+"\r\nb=AS:62\r\na=control:trackID=0\r\n" {
			t.Fatalf("G.711 媒体段不符 %q", body)
		}
		return
	}
	for _, line := range []string{"m=video 0 RTP/AVP 96", "a=rtpmap:96 H265/90000", "a=control:trackID=0", "m=audio 0 RTP/AVP 97", "a=rtpmap:97 mpeg4-generic/44100/1", "a=control:trackID=1"} {
		if !strings.Contains(sdp, line+"\r\n") {
			t.Errorf("SDP 缺少 %s", line)
		}
	}
	if !regexp.MustCompile(`a=fmtp:96 level-id=\d+; profile-id=\d+; tier-flag=[01]; sprop-vps=\S+; sprop-sps=\S+; sprop-pps=\S+\r\n`).MatchString(sdp) {
		t.Fatal("H.265 参数不完整")
	}
}

// probeCodecPlayback 用解码帧验证 SETUP、PLAY 之后的实际媒体。两秒窗口覆盖一个完整的关键帧间隔。
func probeCodecPlayback(t *testing.T, url, transport string, spec harness.StreamSpec) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	args := []string{"-v", "trace", "-rtsp_transport", transport, "-analyzeduration", "1000000", "-read_intervals", "%+2", "-count_frames", "-show_entries", "stream=codec_name,width,height,sample_rate,channels,nb_read_frames:frame=media_type,key_frame,pts_time", "-of", "compact", url}
	var trace bytes.Buffer
	cmd := exec.CommandContext(ctx, "ffprobe", args...)
	cmd.Stderr = &trace
	out, err := cmd.Output()
	for line := range strings.Lines(trace.String()) {
		if strings.HasPrefix(line, "SETUP ") || strings.HasPrefix(line, "PLAY ") || strings.HasPrefix(line, "Transport: ") {
			t.Log(strings.TrimSpace(line))
		}
	}
	if err != nil {
		t.Fatalf("ffprobe %v %s", err, trace.Bytes()[max(0, trace.Len()-1500):])
	}
	want := map[string]string{"g711a": "pcm_alaw|sample_rate=8000", "g711u": "pcm_mulaw|sample_rate=8000", "aac": "aac|sample_rate=44100"}
	audio := "stream|codec_name=" + want[spec.Audio] + "|channels=1|nb_read_frames="
	frames := string(out)
	checkCodecFrames(t, transport, frames, "audio", audio)
	if spec.Video != "" {
		checkCodecFrames(t, transport, frames, "video", "stream|codec_name=hevc|width=320|height=240|nb_read_frames=")
	}
}

// checkCodecFrames 要求每一轨都能从可独立解码的首帧开始，防止只拿到 SDP 中的参数。
func checkCodecFrames(t *testing.T, transport, frames, kind, stream string) {
	t.Helper()
	_, start, ok := strings.Cut(frames, "frame|media_type="+kind+"|")
	first, _, _ := strings.Cut(start, "\n")
	_, summary, found := strings.Cut(frames, stream)
	n, _, _ := strings.Cut(summary, "\n")
	if !ok || !strings.HasPrefix(first, "key_frame=1|") || !found || !regexp.MustCompile(`^[1-9]\d*$`).MatchString(n) {
		t.Fatalf("ffprobe %s %s 首帧或轨道不符 %s %s", transport, kind, first, frames[max(0, len(frames)-420):])
	}
	t.Logf("ffprobe %s %s 首帧 %s %s%s", transport, kind, first, stream, n)
}
