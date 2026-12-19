package conformance

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

// rtspLiveGolden 保存真实拉流的控制响应，动态字段在记录前归一化。
const rtspLiveGolden = "../testdata/golden/rtsp/live.txt"

// TestRTSPLive 先推双轨，再用两个独立客户端检查控制报文和解码帧，防止只有 SDP 没有数据。
func TestRTSPLive(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, transport := range []string{"tcp", "udp"} {
		t.Run(transport, func(t *testing.T) {
			srv := harness.StartServer(t, harness.StartOptions{})
			addr := fmt.Sprintf("127.0.0.1:%d", srv.Ports().RTSP)
			url := "rtsp://" + addr + "/live/chk31"
			push, err := harness.PushRTSP(t.Context(), url, harness.StreamSpec{Video: "h264", Audio: "aac", FPS: 25}, transport)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := push.Stop(); err != nil {
					t.Errorf("推流失败 %v %s", err, push.Logs())
				}
			}()
			if ok, tracks := waitMediaInfoTracks(srv, "chk31"); !ok || len(tracks) != 2 {
				t.Fatalf("未登记 %s", push.Logs())
			}
			if transport == "tcp" {
				checkLiveWire(t, addr, url)
			}
			probeLive(t, url, transport)
		})
	}
}

// probeLive 让 ffprobe 真正解码一秒，检查两条流都能输出帧。
func probeLive(t *testing.T, url, transport string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	args := []string{"-v", "error", "-rtsp_transport", transport, "-analyzeduration", "1000000", "-read_intervals", "%+1", "-count_frames", "-show_entries", "stream=codec_name,width,height,nb_read_frames", "-of", "compact"}
	if strings.HasPrefix(url, "rtsps://127.0.0.1:") {
		args = append(args, "-tls_verify", "0")
	}
	out, err := exec.CommandContext(ctx, "ffprobe", append(args, url)...).CombinedOutput()
	t.Logf("ffprobe %s %s", transport, out)
	if err != nil || !strings.Contains(string(out), "codec_name=h264|width=320|height=240") || !strings.Contains(string(out), "codec_name=aac") || len(regexp.MustCompile(`nb_read_frames=[1-9][0-9]*`).FindAll(out, -1)) != 2 {
		t.Fatalf("双轨解码失败 %v: %s", err, out)
	}
}

// 允许超长：同一连接的三步控制交换需要保留会话 ID 和连续的请求序号。
// checkLiveWire 保留 DESCRIBE、SETUP 和 PLAY 的原始交互日志，金样只屏蔽随机值、时间和端口。
func checkLiveWire(t *testing.T, addr, url string) {
	t.Helper()
	c, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = c.Close() // 尽力清理：测试退出释放连接
	}()
	var got strings.Builder
	var id string
	for i, method := range []string{"DESCRIBE", "SETUP", "PLAY"} {
		u := url
		var h [][2]string
		if id != "" {
			h = append(h, [2]string{"Session", id})
		}
		if method == "SETUP" {
			u += "/streamid=0"
			h = append(h, [2]string{"Transport", "RTP/AVP/TCP;unicast;interleaved=0-1"})
		}
		req := rtspwire.Request(method, u, i+1, h, "")
		if err := c.Write(req); err != nil {
			t.Fatal(err)
		}
		r, err := c.ReadResponse(3 * time.Second)
		t.Logf("%s%+v", req, r)
		if err != nil || r.Status != 200 {
			t.Fatalf("%s: %v %+v", method, err, r)
		}
		if v, ok := r.Header("Session"); ok {
			id, _, _ = strings.Cut(v, ";")
		}
		fmt.Fprintf(&got, "%s %d %s\n", method, r.Status, r.Reason)
		got.WriteString(liveHeaders(r, url, id))
	}
	if os.Getenv("ZLM_RECORD") == "1" {
		if err := os.WriteFile(rtspLiveGolden, []byte(got.String()), 0644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(rtspLiveGolden)
	if err != nil || got.String() != string(want) {
		t.Errorf("控制响应不同 %v\n%s\n期望\n%s", err, got.String(), want)
	}
}

// liveHeaders 忽略头部顺序、日期、会话号、SSRC 和当前帧位置，保留其他控制字段。
func liveHeaders(r *rtspwire.Response, url, id string) string {
	var lines []string
	for _, pair := range r.Headers {
		k, v := pair[0], pair[1]
		switch strings.ToLower(k) {
		case "date":
			v = "<date>"
		case "session":
			v = strings.Replace(v, id, "<session>", 1)
		case "transport":
			v = regexp.MustCompile(`ssrc=[a-fA-F0-9]+`).ReplaceAllString(v, "ssrc=<ssrc>")
		case "rtp-info":
			v = regexp.MustCompile(`(seq|rtptime)=[0-9]+`).ReplaceAllString(v, "${1}=<position>")
		}
		lines = append(lines, k+": "+strings.ReplaceAll(v, url, "<url>"))
	}
	slices.Sort(lines)
	if r.Body != "" {
		// 用带转义的文本保留 SDP 原始换行，避免 Git 在不同平台改写 CRLF。
		lines = append(lines, strconv.Quote(r.Body))
	}
	return strings.Join(lines, "\n") + "\n"
}

// 允许超长：动态分配端口、启停测试进程和检查 TLS 推拉需要共用同一套资源。
// TestRTSPSLive 复用测试证书，检查加密推流和拉流都能解码双轨。
func TestRTSPSLive(t *testing.T) {
	harness.RequireFFmpeg(t)
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target != harness.TargetGo {
		t.Skip("官方镜像的测试端口块没有映射独立 RTSPS 端口")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{{Section: "rtsp", Key: "sslport", Value: port}}})
	url := "rtsps://" + addr + "/live/tls31"
	// 测试证书是自签名的，只有本地回环客户端跳过校验。
	ctx, cancel := context.WithCancel(t.Context())
	push := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-re", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-preset", "ultrafast", "-tune", "zerolatency", "-g", "25", "-c:a", "aac", "-f", "rtsp", "-rtsp_transport", "tcp", "-tls_verify", "0", url)
	var logs strings.Builder
	push.Stderr = &logs
	if err := push.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	defer func() {
		cancel()
		if err := push.Wait(); err != nil && push.ProcessState.ExitCode() != -1 {
			t.Errorf("TLS 推流失败 %v %s", err, logs.String())
		}
	}()
	if ok, tracks := waitMediaInfoTracks(srv, "tls31"); !ok || len(tracks) != 2 {
		t.Fatal("TLS 未登记")
	}
	probeLive(t, url, "tcp")
}

// TestRTSPPublishDenied 确认拒绝发布时保留回调参数并在建流前返回 401。
func TestRTSPPublishDenied(t *testing.T) {
	hs := harness.StartHookServer(t)
	hs.SetHandler(authHookPath+"on_publish", harness.HookHandler{StatusCode: 200, Body: []byte(`{"code":-1,"msg":"no"}`)})
	srv := harness.StartServer(t, harness.StartOptions{Hook: hs, HookNames: []string{"on_publish"}})
	addr := fmt.Sprintf("127.0.0.1:%d", srv.Ports().RTSP)
	p, err := rtspwire.NewPublisher(addr, "rtsp://"+addr+"/live/denied?token=check")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = p.Close() // 尽力清理：结束被拒绝的会话
	}()
	if p.Announce(rtspFramingSetupSDP) || p.Steps[0].Status != 401 {
		t.Fatal(p.Steps)
	}
	calls := authCalls(t, hs.Records())
	if len(calls) != 1 || calls[0].Body["params"] != "token=check" {
		t.Fatalf("回调参数不符 %+v", calls)
	}
}

// TestRTMPToRTSPLive 从同一进程的 RTMP 输入端发布，验证 RTSP 登记后能解码、重播和注销。
func TestRTMPToRTSPLive(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "发布和停止 live/bridge31", Start: harness.StartOptions{
		ExtraOverlays: []harness.ConfigOverlay{{Section: "protocol", Key: "continue_push_ms", Value: "0"}},
	}})
	c.Doc("RTMP 转 RTSP 双轨播放", func(srv harness.Server) (any, error) {
		push, err := harness.PushRTMP(t.Context(), "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/bridge31", harness.StreamSpec{Video: "h264", Audio: "aac", FPS: 25})
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() {
			if err := push.Stop(); err != nil {
				t.Errorf("停止推流失败 %v %s", err, push.Logs())
			}
		})
		if ok, tracks := waitMediaInfoTracks(srv, "bridge31"); !ok || len(tracks) != 2 {
			t.Fatalf("RTSP 双轨未登记 %s", push.Logs())
		}
		addr := harness.ServerAddr(srv, srv.Ports().RTSP)
		url := "rtsp://" + addr + "/live/bridge31"
		sdp := describeBridge(t, addr, url)
		probeLive(t, url, "tcp")
		probeLive(t, url, "udp")
		if err := push.Stop(); err != nil {
			return nil, err
		}
		shellWaitFor(t, "RTSP 转协议源注销", func() bool {
			r := shellAPI(t, srv, "isMediaOnline", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", "bridge31")
			return r["code"] == float64(0) && r["online"] == false
		})
		return sdp, srv.Alive()
	})
}

// describeBridge 单独取转协议源的 SDP，防止播放器自动修复错误参数而掩盖差异。
func describeBridge(t *testing.T, addr, url string) string {
	t.Helper()
	c, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = c.Close() // 尽力清理：读完描述就释放连接
	}()
	if err := c.Write(rtspwire.Request("DESCRIBE", url, 1, nil, "")); err != nil {
		t.Fatal(err)
	}
	r, err := c.ReadResponse(3 * time.Second)
	if err != nil || r.Status != 200 {
		t.Fatalf("DESCRIBE 失败 %v %+v", err, r)
	}
	t.Log(r.Body)
	return r.Body
}
