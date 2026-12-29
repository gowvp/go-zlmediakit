package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// chromeMinFrames 超过样片的一组关键帧间隔，排除只显示封面或解码一帧的情况。
const chromeMinFrames = 18

type chromeStats struct {
	ICE, State, Codec, Audio, Channel                                                                                            string
	MS, FirstFrame, Frames, Keys, Width, Height, Presented, Packets, Lost, Nack, Pli, Retransmitted, Rate, Samples, AudioPackets int
	Energy, Peak                                                                                                                 float64
	Messages                                                                                                                     []string
}

// chromeCase 为各组真实播放分配独立的服务器。显式关闭补静音轨，保证接收结果能追溯到实际源。
func chromeCase(t *testing.T, room bool) *harness.Case {
	t.Helper()
	chromePath(t)
	harness.RequireFFmpeg(t)
	return harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "在隔离实例发布、播放和注销浏览器媒体源", Start: harness.StartOptions{
		EnableSignaling: room, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("rtc", "tcpPort", "0"), hlsOverlay("protocol", "add_mute_audio", "0"), hlsOverlay("protocol", "continue_push_ms", "0")},
	}})
}

// browserPublish 用相同的 H264 测试图隔离音频来源，FFmpeg 收到 q 后正常退出才能算推流成功。
func browserPublish(t *testing.T, s harness.Server, stream string, whip bool) func() {
	t.Helper()
	audio, format, url := "aac", "flv", "rtmp://"+harness.ServerAddr(s, s.Ports().RTMP)+"/live/"+stream
	if whip {
		audio, format, url = "libopus", "whip", s.HTTPBaseURL()+whipURL+stream
	}
	return runBrowserFFmpeg(t, s, stream, []string{"-v", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=15", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-c:v", "libx264", "-threads", "1", "-profile:v", "baseline", "-bf", "0", "-g", "15", "-pix_fmt", "yuv420p", "-preset", "ultrafast", "-c:a", audio, "-ar", "48000", "-ac", "2", "-f", format, url})
}

// runBrowserFFmpeg 让不同码率的测试源共用注销和退出检查，防止后台推流影响下一次连接。
func runBrowserFFmpeg(t *testing.T, s harness.Server, stream string, args []string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	var log bytes.Buffer
	cmd.Stderr = &log
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		_, writeErr := io.WriteString(stdin, "q\n")
		timer := time.AfterFunc(rtcDeadline, cancel)
		defer timer.Stop()
		if err := errors.Join(writeErr, stdin.Close(), cmd.Wait()); err != nil {
			t.Error(err, log.String())
		}
		t.Logf("FFmpeg %s 退出码 %d", stream, cmd.ProcessState.ExitCode())
	})
	t.Cleanup(stop)
	codecOnline(t, s, stream, true)
	return func() { stop(); codecOnline(t, s, stream, false) }
}

// play 让浏览器发起真实 offer，原生和 WHEP 分开验证 HTTP 状态，再将原始应答交给浏览器。
func (b *rtcChrome) play(t *testing.T, s harness.Server, stream string, relay int) string {
	t.Helper()
	data := strings.HasPrefix(stream, "room")
	var offer string
	b.eval(t, fmt.Sprintf("offer(%q,%t)", s.Target().String()+"   /   live/"+stream, data), &offer)
	path := rtcPath + "type=play&app=live&stream=" + stream
	if relay != 0 {
		path = whepURL + stream
	}
	status, body, loc := whipRequest(t, s.HTTPBaseURL()+path, offer)
	if relay == 0 {
		var a struct {
			Code      int
			Type, SDP string
		}
		if status != 200 || json.Unmarshal([]byte(body), &a) != nil || a.Code != 0 || a.Type != "answer" || a.SDP == "" {
			t.Fatal("原生播放应答无效", status, body)
		}
		body = a.SDP
		audio, _, _ := strings.Cut(body, "m=video ")
		if !strings.Contains(audio, "m=audio ") || !strings.Contains(audio, "a=inactive\r\n") {
			t.Fatal("没有将不支持的音频标为 inactive")
		}
	} else {
		if status != 201 || loc == "" {
			t.Fatal("WHEP 协商失败", status, body)
		}
		body = strings.ReplaceAll(body, " 127.0.0.1 "+strconv.Itoa(s.Ports().RTCUDP)+" typ host", " 127.0.0.1 "+strconv.Itoa(relay)+" typ host")
	}
	for line := range strings.SplitSeq(body, "\r\n") {
		if strings.HasPrefix(line, "m=") || strings.HasPrefix(line, "a=rtpmap:") || line == "a=inactive" {
			t.Log("SDP", status, line)
		}
	}
	if data && (!strings.Contains(body, "m=application ") || strings.Contains(body, "m=application 0 ") != (s.Target() == harness.TargetOracle)) {
		t.Fatal("数据通道协商结果不符合构建能力")
	}
	b.eval(t, "pc.setRemoteDescription({type:'answer',sdp:"+strconv.Quote(body)+"})", nil)
	return loc
}

// observe 将动态计数留在日志，等待目标帧、播放器实际显示和轨道统计同步，不能只判断 ICE 状态。
func (b *rtcChrome) observe(t *testing.T, ready func(chromeStats) bool) chromeStats {
	t.Helper()
	var v chromeStats
	defer func() { t.Logf("Chrome %+v", v) }()
	shellWaitFor(t, "Chrome 接收与解码", func() bool {
		v = chromeStats{}
		b.eval(t, "stats()", &v)
		return v.State == "connected" && (v.ICE == "connected" || v.ICE == "completed") && v.FirstFrame > 0 && v.Presented > 0 && v.Keys > 0 && v.Width == 320 && v.Height == 240 && ready(v)
	})
	return v
}

// snapshot 抓取当前画面，只用无随机性的轨道数据做金样；帧数、耗时和包数随运行调度变化。
func (b *rtcChrome) snapshot(t *testing.T, c *harness.Case, label string) {
	t.Helper()
	var v chromeStats
	b.eval(t, "show()", &v)
	t.Logf("%s %+v", label, v)
	b.capture(t, c.Server().Target().String()+"-"+label)
	whipDoc(c, label, []any{v.State, v.Codec, v.Width, v.Height, v.Audio, v.Rate})
}

// TestRTCBrowserCodecs 用真实的 IVF 压缩帧和 RTMP 双轨验证浏览器终端，拒绝自动换编码或误报 AAC 可播。
func TestRTCBrowserCodecs(t *testing.T) {
	c := chromeCase(t, false)
	s := c.Server()
	b := openChrome(t)
	for _, v := range []rtcCodecCase{
		{"vp8", "video/VP8", ""}, {"vp9", "video/VP9", ""}, {"av1", "video/AV1", ""}, {"aac", "video/H264", "audio/AAC"},
	} {
		t.Run(v.name, func(t *testing.T) {
			var stop func()
			if v.name == "aac" {
				stop = browserPublish(t, s, v.name, false)
				checkBrowserAAC(t, s, v.name)
			} else {
				stop = v.publish(t, s)
			}
			b.play(t, s, v.name, 0)
			r := b.observe(t, func(p chromeStats) bool { return p.Frames >= chromeMinFrames && p.MS >= 1000 })
			if r.Codec != v.video || r.AudioPackets != 0 || r.Samples != 0 || r.Energy != 0 || r.Peak != 0 {
				t.Fatalf("浏览器轨道不符 %+v", r)
			}
			b.snapshot(t, c, v.name)
			b.eval(t, "pc.close()", nil)
			stop()
		})
	}
}

// checkBrowserAAC 先从相同流的 RTMP 出口独立读取轨道，排除测试源本身漏掉 AAC。
func checkBrowserAAC(t *testing.T, s harness.Server, name string) {
	t.Helper()
	tracks, err := harness.Probe(t.Context(), "rtmp://"+harness.ServerAddr(s, s.Ports().RTMP)+"/live/"+name, shellPollTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("ffprobe", tracks)
	for _, tr := range tracks {
		if tr.CodecName == "aac" && tr.SampleRate == 48000 && tr.Channels == 2 {
			return
		}
	}
	t.Fatal("源缺少 48kHz 双声道 AAC")
}
