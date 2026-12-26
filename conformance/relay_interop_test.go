package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

const (
	// 默认握手和保活都是 15 秒，持续接收要越过这两条线。
	relayWindow = 18
	// 实际接收时间必须跨过默认保活期限。
	relayKeepAlive = 15 * time.Second
	// 两秒窗口允许从首个 GOP 中间加入，但不能只播短片段。
	relayMinMedia = 1.5
	// 解码进程启动和等待首个关键帧的额外时间，容器里也沿用这个上限。
	relayStartup = 15 * time.Second
)

// TestRelayContinuity 同一路 RTSP 入站后并行做 RTMPS 拉流和推流，检查停止及原名重连不会读到旧缓存。
func TestRelayContinuity(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "推流和并发创建、回收两路加密代理", Start: harness.StartOptions{
		EnableRTMPS: true, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("protocol", "continue_push_ms", "0")},
	}})
	c.Doc("跨协议长连和重接", func(s harness.Server) (any, error) {
		for i, seconds := range []int{relayWindow, 2} {
			_, camera := proxyCamera(t, s, "rtsp")
			// addStreamPusherProxy 使用转出的 RTMP 源，原生 RTSP 双轨登记时它可能还没上线。
			shellWaitFor(t, "RTMP 转出上线", func() bool { return streamOnline(s, "camerartsp") })
			t.Run(fmt.Sprintf("接入%d", i), func(t *testing.T) {
				for _, push := range []bool{false, true} {
					t.Run(fmt.Sprintf("推流%t", push), func(t *testing.T) {
						t.Parallel()
						relaySecure(t, s, push, seconds)
					})
				}
			})
			if err := camera.Stop(); err != nil {
				return nil, err
			}
			shellWaitFor(t, "摄像头注销", func() bool { return !streamOnline(s, "camerartsp") })
		}
		if err := s.Alive(); err != nil {
			return nil, err
		}
		return true, nil
	})
}

// relaySecure 让两个客户端共享原摄像头，关掉一端不应影响另一端。
func relaySecure(t *testing.T, s harness.Server, push bool, seconds int) {
	t.Helper()
	dst := "pulled105"
	addr := "rtmps://" + harness.ServerAddr(s, s.Ports().Shell) + "/live/"
	add, del := "addStreamProxy", "delStreamProxy"
	args := []string{"stream", dst, "url", addr + "camerartsp?token=a%2Bb", "enable_hls", "0"}
	if push {
		dst = "pushed105"
		add, del = pusherAdd, pusherDel
		args = []string{"schema", "rtmp", "stream", "camerartsp", "dst_url", addr + dst + "?token=c%2Bd"}
	}
	args = append(args, "vhost", pusherVhost, "app", "live", "retry_count", "1")
	res := shellAPI(t, s, add, args...)
	data, _ := res["data"].(map[string]any)
	key, _ := data["key"].(string)
	if res["code"] != float64(0) || key == "" {
		t.Fatalf("%s 失败 %v", add, res)
	}
	shellWaitFor(t, "代理上线", func() bool { return streamOnline(s, dst) })
	raw := "rtsp://" + harness.ServerAddr(s, s.Ports().RTSP) + "/live/" + dst
	decodeRelay(t, seconds, []string{"-rtsp_transport", "tcp", "-i", raw}, "")
	if r := shellAPI(t, s, del, "key", key); r["code"] != float64(0) {
		t.Fatal(r)
	}
	shellWaitFor(t, "删除后注销", func() bool { return !streamOnline(s, dst) })
	if !streamOnline(s, "camerartsp") {
		t.Fatal("删除代理误关同源")
	}
}

// decodeRelay 以实际解码帧计数和墙钟时间防止只收到轨道头、起播缓存或中途断流。
// 组播发送端禁回环，所以在另一个网络命名空间读 SDP 并接收两个端口。
func decodeRelay(t *testing.T, seconds int, input []string, sdp string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Duration(seconds)*time.Second+relayStartup)
	defer cancel()
	args := []string{"-v", "error", "-analyzeduration", "1000000", "-read_intervals", fmt.Sprintf("%%+%d", seconds), "-count_frames", "-show_entries", "stream=codec_name,width,height,sample_rate,nb_read_frames", "-of", "compact"}
	args = append(args, input...)
	name := "ffprobe"
	if sdp != "" {
		args = append([]string{"run", "--rm", "-i", "--platform", harness.OraclePlatform(), "--entrypoint", "/usr/bin/ffprobe", harness.OracleImage()}, args...)
		name = "docker"
	}
	start := time.Now()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(sdp)
	out, err := cmd.CombinedOutput()
	elapsed := time.Since(start)
	t.Logf("接收 %v %s", elapsed, out)
	if err != nil || seconds == relayWindow && elapsed <= relayKeepAlive {
		t.Fatalf("接收中断 %v %v", err, elapsed)
	}
	// 每秒输入 15 个视频帧和约 43 个 AAC 帧，允许从一个 GOP 中间加入。
	for kind, minFrames := range map[string]int{"h264[|]width=320[|]height=240": (seconds - 1) * 15, "aac[|]sample_rate=44100": (seconds - 1) * 40} {
		m := regexp.MustCompile("codec_name=" + kind + "[|]nb_read_frames=([0-9]+)").FindSubmatch(out)
		if m == nil {
			t.Fatalf("没有解码出 %s", kind)
		}
		n, err := strconv.Atoi(string(m[1]))
		if err != nil || n < minFrames {
			t.Fatalf("%s 帧数 %d 预期至少 %d %v", kind, n, minFrames, err)
		}
	}
}

// TestMulticastLive 在独立容器里接收协商到的两个组播端口，不修改待测套接字的回送设置。
func TestMulticastLive(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "发布双轨流，在隔离容器接收 RTP 组播", Start: harness.StartOptions{LinuxFFmpeg: true, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("multicast", "udpTTL", "1")}}})
	c.Doc("跨网络命名空间实收", func(s harness.Server) (any, error) {
		raw, camera := proxyCamera(t, s, "rtsp")
		conn, err := rtspwire.Dial(harness.ServerAddr(s, s.Ports().RTSP))
		if err != nil {
			return nil, err
		}
		defer func() {
			_ = conn.Close() // 尽力清理：释放两路组播订阅
		}()
		sdp := multicastSDP(t, conn, raw)
		decodeRelay(t, 3, []string{"-protocol_whitelist", "pipe,udp,rtp", "-f", "sdp", "-i", "pipe:0"}, sdp)
		if err := camera.Stop(); err != nil {
			return nil, err
		}
		return []string{"h264", "aac"}, s.Alive()
	})
}

// multicastSDP 从实际 SETUP 的 Transport 生成接收端地址，不假定服务分配的端口。
func multicastSDP(t *testing.T, c *rtspwire.Client, raw string) string {
	t.Helper()
	var session, sdp string
	for i, method := range []string{"DESCRIBE", "SETUP", "SETUP"} {
		uri := raw
		var h [][2]string
		if session != "" {
			h = append(h, [2]string{"Session", session})
		}
		if i > 0 {
			uri += fmt.Sprintf("/streamid=%d", i-1)
			h = append(h, [2]string{"Transport", "RTP/AVP;multicast"})
		}
		if err := c.Write(rtspwire.Request(method, uri, i+1, h, "")); err != nil {
			t.Fatal(err)
		}
		r, err := c.ReadResponse(3 * time.Second)
		if err != nil || r.Status != 200 {
			t.Fatalf("%s 失败 %v %+v", method, err, r)
		}
		if id, ok := r.Header("Session"); ok {
			session, _, _ = strings.Cut(id, ";")
		}
		if i == 0 {
			sdp = r.Body
			continue
		}
		transport, ok := r.Header("Transport")
		if !ok {
			t.Fatal("组播 SETUP 没有 Transport")
		}
		m := regexp.MustCompile(`^RTP/AVP;multicast;destination=([0-9.]+);source=[0-9.]+;port=([0-9]+)-[0-9]+;ttl=1;`).FindStringSubmatch(transport)
		if m == nil {
			t.Fatal(transport)
		}
		sdp = strings.Replace(sdp, "c=IN IP4 0.0.0.0", "c=IN IP4 "+m[1]+"/1", 1)
		sdp = strings.Replace(sdp, " 0 RTP/AVP ", " "+m[2]+" RTP/AVP ", 1)
	}
	return sdp
}

// TestRelayErrors 先保证源实际存在，再检查目标地址错误，防止被源不存在的分支掩盖。
func TestRelayErrors(t *testing.T) {
	harness.RequireFFmpeg(t)
	s := harness.StartServer(t, harness.StartOptions{})
	_, camera := proxyCamera(t, s, "rtmp")
	for _, tc := range []struct {
		dst, msg string
		code     float64
	}{
		{"bad url", "not supported push schema:bad url", -400},
		{"rtsp://127.0.0.1:1/live/mismatch", " media source (schema) and  push url not match", -400},
		{"rtmp://127.0.0.1:1/live/refused", "connection refused", -1},
	} {
		t.Run(tc.dst, func(t *testing.T) {
			r := relayError(t, s, tc.dst)
			list := shellAPI(t, s, pusherList)
			t.Logf("目标 %q 发布 %v 列表 %v", tc.dst, r, list)
			if list["code"] != float64(0) {
				t.Fatal("无法核对列表")
			}
			// 官方对不支持的协议有时在异步线程抛错，10 秒无响应并留键，保留该差异和列表证据。
			if s.Target() == harness.TargetOracle && tc.code == -400 && r == nil {
				return
			}
			if r["code"] != tc.code || r["msg"] != tc.msg {
				t.Fatalf("错误响应 %v", r)
			}
			if s.Target() == harness.TargetGo && list["data"] != nil {
				t.Fatalf("任务未回收 %v", list)
			}
		})
	}
	if err := camera.Stop(); err != nil {
		t.Fatal(err)
	}
}

// relayError 仅对官方的异步异常保留完整的 10 秒观察窗口，返回超时与返回错误分别记录。
func relayError(t *testing.T, s harness.Server, dst string) map[string]any {
	t.Helper()
	q := url.Values{"secret": {s.Secret()}, "schema": {"rtmp"}, "vhost": {pusherVhost}, "app": {"live"}, "stream": {"camerartmp"}, "dst_url": {dst}, "retry_count": {"1"}, "timeout_sec": {"1"}}
	ctx, cancel := context.WithTimeout(t.Context(), shellAPITimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.HTTPBaseURL()+"/index/api/"+pusherAdd+"?"+q.Encode(), nil)
	if err != nil {
		t.Fatal("构造异常推流请求失败")
	}
	resp, err := http.DefaultClient.Do(req)
	if errors.Is(err, context.DeadlineExceeded) {
		t.Log("代理请求在观察期内未返回")
		return nil
	}
	if err != nil {
		t.Fatal("代理请求失败")
	}
	defer func() {
		_ = resp.Body.Close() // 尽力清理：关闭异常请求的响应体
	}()
	var result map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

// TestRTSPRemuxFrames 关闭直通后从 TCP 和 UDP 同时读取双轨，比较真实解码结果和每轨显示时间。
func TestRTSPRemuxFrames(t *testing.T) {
	harness.RequireFFmpeg(t)
	s := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtsp", "directProxy", "0")}})
	raw, camera := proxyCamera(t, s, "rtsp")
	t.Run("双轨播放", func(t *testing.T) {
		for _, transport := range []string{"tcp", "udp"} {
			t.Run(transport, func(t *testing.T) {
				t.Parallel()
				readRemuxFrames(t, raw, transport)
			})
		}
	})
	if err := camera.Stop(); err != nil {
		t.Fatal(err)
	}
}

// readRemuxFrames 取解码后的关键帧和 PTS，用两秒的实际观测排除起播后停顿。
func readRemuxFrames(t *testing.T, raw, transport string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), relayStartup)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-rtsp_transport", transport, "-analyzeduration", "1000000", "-read_intervals", "%+2", "-count_frames", "-show_entries", "stream=codec_name,width,height,sample_rate,channels,nb_read_frames:frame=media_type,key_frame,pts_time", "-of", "compact", raw).CombinedOutput()
	if err != nil {
		t.Fatalf("解码失败 %v %s", err, out)
	}
	frames := string(out)
	checkCodecFrames(t, transport, frames, "video", "stream|codec_name=h264|width=320|height=240|nb_read_frames=")
	checkCodecFrames(t, transport, frames, "audio", "stream|codec_name=aac|sample_rate=44100|channels=1|nb_read_frames=")
	for _, kind := range []string{"audio", "video"} {
		pts := regexp.MustCompile("frame[|]media_type="+kind+"[|]key_frame=[01][|]pts_time=(-?[0-9.]+)").FindAllStringSubmatch(frames, -1)
		var first, last float64
		// 官方 AACRtpDecoder 在首个聚合包上使用相同的 DTS，实测起播时可连续出现多个零。
		// 音频要求单调不减，视频严格递增。另核对每条轨道的有效跨度和独立时间戳数。
		unique := 0
		for i, p := range pts {
			stamp, err := strconv.ParseFloat(p[1], 64)
			if err != nil || i > 0 && (stamp < last || stamp == last && kind == "video") {
				t.Fatalf("%s 第 %d 帧时间戳异常 %s，前帧 %f", kind, i, p[1], last)
			}
			if i == 0 || stamp != last {
				unique++
			}
			if i == 0 {
				first = stamp
			}
			last = stamp
		}
		t.Logf("%s %d 帧，PTS %.6f～%.6f", kind, len(pts), first, last)
		if last-first < relayMinMedia || unique < map[string]int{"video": 22, "audio": 60}[kind] {
			t.Fatalf("%s 时长不足", kind)
		}
	}
}
