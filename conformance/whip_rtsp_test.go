package conformance

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// whipRTSPPushSeconds 是 ffmpeg 推 WHIP 的总时长：要够先探测、再读取两秒，最后留出自然结束的余量。
	whipRTSPPushSeconds = 8
	// whipRTSPReadSeconds 是 RTSP 播放端实际解码的媒体时长。
	whipRTSPReadSeconds = 2
	// whipRTSPMinVideo、whipRTSPMinAudio 是读取窗口内至少应解出的帧数，远低于理论值，只用来区分有无数据。
	whipRTSPMinVideo = 10
	whipRTSPMinAudio = 20
	// whipRTSPWait 是单次 RTSP 请求或 ffprobe 的最长等待时间。
	whipRTSPWait = 15 * time.Second
)

// whipRTSPStream 是 ffprobe 看到的一条轨道里对外可见的参数。
type whipRTSPStream struct {
	Type       string `json:"type"`
	Codec      string `json:"codec"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	SampleRate int    `json:"sampleRate,omitempty"`
	Channels   int    `json:"channels,omitempty"`
}

// whipRTSPPlay 汇总一次 RTSP 实际播放的结果。
type whipRTSPPlay struct {
	Streams []whipRTSPStream `json:"streams"`
	// VideoOK、AudioOK 表示读取窗口内解出的对应帧数达到下限。
	VideoOK bool `json:"videoOk"`
	AudioOK bool `json:"audioOk"`
}

// whipRTSPPush 用 ffmpeg 通过 WHIP 推 H.264，withAudio 为真时再加 Opus 双声道，返回等待推流自然结束的函数。
func whipRTSPPush(t *testing.T, srv harness.Server, name string, withAudio bool) func() {
	t.Helper()
	args := []string{"-v", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=15"}
	if withAudio {
		args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000")
	}
	args = append(args, "-c:v", "libx264", "-threads", "1", "-profile:v", "baseline", "-bf", "0", "-g", "15", "-pix_fmt", "yuv420p", "-preset", "ultrafast")
	if withAudio {
		args = append(args, "-c:a", "libopus", "-ar", "48000", "-ac", "2")
	}
	args = append(args, "-t", strconv.Itoa(whipRTSPPushSeconds), "-f", "whip", srv.HTTPBaseURL()+whipURL+name)
	return whipRTSPStart(t, name, args)
}

// whipRTSPStart 启动 WHIP 推流并检查退出码，所有场景都要在测试中断时回收子进程。
func whipRTSPStart(t *testing.T, name string, args []string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*rtcDeadline)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	var log bytes.Buffer
	cmd.Stderr = &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Log(name, err, log.String())
		}
	})
	return func() {
		if err := <-done; err != nil {
			t.Fatalf("ffmpeg %s %v %s", name, err, log.String())
		}
	}
}

// whipRTSPOnline 等待 RTSP 协议下的在线状态变成期望值，不靠固定睡眠。
func whipRTSPOnline(t *testing.T, srv harness.Server, name string, want bool) {
	t.Helper()
	codecOnline(t, srv, name, want)
}

// whipRTSPDescribe 用最简单的 TCP 请求发一次 DESCRIBE，返回状态码和 SDP 里从第一个 m= 行开始的全部媒体段文本（按出现顺序）。
func whipRTSPDescribe(t *testing.T, srv harness.Server, name string) (int, []string) {
	t.Helper()
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	conn, err := net.DialTimeout("tcp", addr, whipRTSPWait)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = conn.Close() // 尽力清理：只发了一次请求
	}()
	if err := conn.SetDeadline(time.Now().Add(whipRTSPWait)); err != nil {
		t.Fatal(err)
	}
	req := fmt.Sprintf("DESCRIBE rtsp://%s/live/%s RTSP/1.0\r\nCSeq: 1\r\nAccept: application/sdp\r\n\r\n", addr, name)
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(conn)
	status, length := whipRTSPReadHead(t, r)
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		t.Fatal(err)
	}
	var media []string
	for line := range strings.SplitSeq(string(body), "\r\n") {
		if strings.HasPrefix(line, "m=") || len(media) > 0 && line != "" {
			media = append(media, line)
		}
	}
	return status, media
}

// whipRTSPReadHead 读出响应的状态码和 Content-Length。
func whipRTSPReadHead(t *testing.T, r *bufio.Reader) (status, length int) {
	t.Helper()
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if f := strings.Fields(line); len(f) >= 2 {
		var err error
		if status, err = strconv.Atoi(f[1]); err != nil {
			t.Fatalf("状态码不是数字 %q", line)
		}
	}
	for {
		line, err = r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		line = strings.TrimSpace(line)
		if line == "" {
			return status, length
		}
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(k, "Content-Length") {
			var err error
			if length, err = strconv.Atoi(strings.TrimSpace(v)); err != nil {
				t.Fatalf("Content-Length 不是数字 %q", line)
			}
		}
	}
}

// whipRTSPDecode 用 ffprobe 通过 TCP 拉 RTSP，在读取窗口内真正解码，返回轨道参数和各类型解出的帧数是否达标。
func whipRTSPDecode(t *testing.T, srv harness.Server, name string) whipRTSPPlay {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), whipRTSPWait)
	defer cancel()
	url := "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/" + name
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-rtsp_transport", "tcp", "-read_intervals", "%+"+strconv.Itoa(whipRTSPReadSeconds),
		"-show_entries", "stream=codec_type,codec_name,width,height,sample_rate,channels:frame=media_type", "-print_format", "json", "-show_streams", "-show_frames", url).Output()
	if err != nil {
		t.Fatalf("ffprobe %s 失败 %v", url, err)
	}
	doc := whipRTSPParse(t, out)
	var play whipRTSPPlay
	for _, s := range doc.Streams {
		rate := 0
		if s.SampleRate != "" {
			var err error
			if rate, err = strconv.Atoi(s.SampleRate); err != nil {
				t.Fatalf("采样率不是数字 %q", s.SampleRate)
			}
		}
		play.Streams = append(play.Streams, whipRTSPStream{Type: s.Type, Codec: s.Codec, Width: s.Width, Height: s.Height, SampleRate: rate, Channels: s.Channels})
	}
	count := map[string]int{}
	for _, f := range doc.Frames {
		count[f.Type]++
	}
	t.Logf("%s 读取窗口内解码帧 %v", name, count)
	play.VideoOK, play.AudioOK = count["video"] >= whipRTSPMinVideo, count["audio"] >= whipRTSPMinAudio
	return play
}

// whipRTSPProbe 是 ffprobe 的 JSON 输出里用到的部分：轨道参数和逐帧的媒体类型。
type whipRTSPProbe struct {
	Streams []struct {
		Type       string `json:"codec_type"`
		Codec      string `json:"codec_name"`
		Width      int    `json:"width"`
		Height     int    `json:"height"`
		SampleRate string `json:"sample_rate"`
		Channels   int    `json:"channels"`
	} `json:"streams"`
	Frames []struct {
		Type string `json:"media_type"`
	} `json:"frames"`
}

// whipRTSPParse 解析 ffprobe 的 JSON 输出，解析失败直接让用例失败。
func whipRTSPParse(t *testing.T, out []byte) whipRTSPProbe {
	t.Helper()
	var doc whipRTSPProbe
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("解析 ffprobe 输出失败 %v", err)
	}
	return doc
}

// whipRTSPRun 完成一次完整流程：推 WHIP、等 RTSP 在线、DESCRIBE、实际解码、推流结束后注销并再次 DESCRIBE。
func whipRTSPRun(t *testing.T, srv harness.Server, name string, withAudio bool) (any, error) {
	wait := whipRTSPPush(t, srv, name, withAudio)
	whipRTSPOnline(t, srv, name, true)
	status, sdp := whipRTSPDescribe(t, srv, name)
	play := whipRTSPDecode(t, srv, name)
	wait()
	whipRTSPOnline(t, srv, name, false)
	after, left := whipRTSPDescribe(t, srv, name)
	if len(left) > 0 {
		t.Fatalf("流已注销，却仍返回了媒体段 %v", left)
	}
	return map[string]any{"describe": map[string]any{"status": status, "media": sdp}, "play": play, "afterStop": after}, nil
}

// requireWHIPMuxer 检查推流工具的实际能力，避免在缺少 WHIP 输出支持时误判服务行为。
func requireWHIPMuxer(t *testing.T) {
	t.Helper()
	harness.RequireFFmpeg(t)
	if out, err := exec.Command("ffmpeg", "-hide_banner", "-muxers").CombinedOutput(); err != nil || !bytes.Contains(out, []byte(" whip ")) {
		t.Skip("需要支持 WHIP 的 ffmpeg")
	}
}

// TestWHIPRTSPDenied 让播放 Hook 拒绝一条真实在线的 WHIP 流，检查客户端拿不到可用的媒体段。
func TestWHIPRTSPDenied(t *testing.T) {
	requireWHIPMuxer(t)
	h := harness.StartHookServer(t)
	denyFlow(h, flowPlayPath)
	c := rtcCase(t, h, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("hook", "retry", "0"))
	c.Doc("拒绝播放", func(srv harness.Server) (any, error) {
		const name = "whip_rtsp_denied"
		wait := whipRTSPPush(t, srv, name, true)
		whipRTSPOnline(t, srv, name, true)
		status, media := whipRTSPDescribe(t, srv, name)
		hlsMustRecords(t, h, flowPlayPath, 1)
		wait()
		whipRTSPOnline(t, srv, name, false)
		return map[string]any{"status": status, "media": media}, nil
	})
}

// TestWHIPRTSPDemand 开启按需输出后在同一进程内两次推播同名流，验证上一次注销后仍可重新解码。
func TestWHIPRTSPDemand(t *testing.T) {
	requireWHIPMuxer(t)
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "maxStreamWaitMS", "500"), hlsOverlay("protocol", "rtsp_demand", "1"))
	for _, phase := range []string{"首次推流", "同名重推"} {
		c.Doc(phase, func(srv harness.Server) (any, error) { return whipRTSPRun(t, srv, "whip_rtsp_demand", true) })
	}
}

// TestWHIPRTSPPlay WHIP 推入的流可以直接用 RTSP 播放：H.264 与 Opus 双轨、只有视频两种情形，
// 都要拿到有效 SDP 并解出真实帧，推流结束后源被回收，再次 DESCRIBE 与官方一致。
func TestWHIPRTSPPlay(t *testing.T) {
	requireWHIPMuxer(t)
	for _, tc := range []struct {
		name  string
		audio bool
	}{{"whip_rtsp_av", true}, {"whip_rtsp_v", false}} {
		t.Run(tc.name, func(t *testing.T) {
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestWHIPRTSPPlay_" + tc.name, Mutates: "WHIP 推流后用 RTSP 播放", Start: harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "maxStreamWaitMS", "500")}}})
			c.Doc("播放结果", func(srv harness.Server) (any, error) { return whipRTSPRun(t, srv, tc.name, tc.audio) })
		})
	}
}
