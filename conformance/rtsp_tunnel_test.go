package conformance

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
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
	// 固定请求路径，确保配对只看请求头里的标识。
	tunnelPath = "/live/http137"
	// 一次交换的上限包含本地容器转发时间。
	tunnelWait = 4 * time.Second
)

// tunnelDial 在 RTSP 端口发 HTTP 握手，POST 使用播放器常见的超长声明并允许首条信令粘包。
func tunnelDial(t *testing.T, addr, method, cookie, body string) *rtspwire.Client {
	t.Helper()
	c, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close() // 尽力清理：测试中可能已主动断开
	})
	head := fmt.Sprintf("%s %s HTTP/1.0\r\nHost: %s\r\n", method, tunnelPath, addr)
	if cookie != "" {
		head += "x-sessioncookie: " + cookie + "\r\n"
	}
	if method == "POST" {
		head += "Content-Type: application/x-rtsp-tunnelled\r\nContent-Length: 32767\r\n"
	}
	if err := c.Write([]byte(head + "\r\n" + body)); err != nil {
		t.Fatal(err)
	}
	return c
}

// tunnelOK 检查两条连接各自的 HTTP 确认，避免把直接返回的 RTSP 报文当成握手成功。
func tunnelOK(t *testing.T, c *rtspwire.Client) *rtspwire.Client {
	t.Helper()
	r, err := c.ReadResponse(tunnelWait)
	if err != nil || r.Version != "HTTP/1.0" || r.Status != 200 || r.Reason != "OK" {
		t.Fatalf("握手 %v %+v", err, r)
	}
	for k, want := range map[string]string{"Cache-Control": "no-store", "Pragma": "no-store", "Content-Type": "application/x-rtsp-tunnelled", "CSeq": "0"} {
		if got, ok := r.Header(k); !ok || got != want {
			t.Fatalf("握手字段 %s=%q，期望 %q", k, got, want)
		}
	}
	return c
}

// tunnelResponse 只从 GET 侧读明文控制报文，校验序号来判断顺序和会话归属。
func tunnelResponse(t *testing.T, c *rtspwire.Client, seq, status int) *rtspwire.Response {
	t.Helper()
	r, err := c.ReadResponse(tunnelWait)
	if err != nil || r.Version != "RTSP/1.0" || r.Status != status {
		t.Fatalf("序号 %d，期望状态 %d，收到 %v %+v", seq, status, err, r)
	}
	if got, ok := r.Header("CSeq"); !ok || got != strconv.Itoa(seq) {
		t.Fatalf("序号 %q，期望 %d", got, seq)
	}
	return r
}

// tunnelSend 按四字符边界分两次发送，覆盖上游按读事件解码时能还原的半包。
func tunnelSend(t *testing.T, post *rtspwire.Client, request []byte) {
	t.Helper()
	data := base64.StdEncoding.EncodeToString(request)
	for _, part := range []string{data[:8], data[8:]} {
		if err := post.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
}

// tunnelEOF 确认对端关闭之前没有额外响应，避免误把错误状态码当成拒绝配对。
func tunnelEOF(t *testing.T, c *rtspwire.Client) {
	t.Helper()
	if r, err := c.ReadResponse(tunnelWait); !errors.Is(err, io.EOF) {
		t.Fatalf("期望断开，收到 %v %+v", err, r)
	}
}

// TestRTSPTunnelPair 先覆盖未配对的同名 GET，再交错发送两组请求，确认标识只消费一次。
func TestRTSPTunnelPair(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{{Section: "rtsp", Key: "handshakeSecond", Value: "2"}}})
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	url := "rtsp://" + addr + tunnelPath
	tunnelEOF(t, tunnelDial(t, addr, "POST", "unknown", ""))
	old := tunnelOK(t, tunnelDial(t, addr, "GET", "a", ""))
	a := tunnelOK(t, tunnelDial(t, addr, "GET", "a", ""))
	b := tunnelOK(t, tunnelDial(t, addr, "GET", "", ""))
	first := base64.StdEncoding.EncodeToString(rtspwire.Request("OPTIONS", url, 11, nil, ""))
	pa := tunnelOK(t, tunnelDial(t, addr, "POST", "a", first))
	pb := tunnelOK(t, tunnelDial(t, addr, "POST", "", ""))
	tunnelEOF(t, tunnelDial(t, addr, "POST", "a", ""))
	// 官方版在两个 POST 同时可读时偶尔返回另一连接的序号。这里逐次确认，Go 版另用 TestTunnelIsolation 并发检查。
	tunnelResponse(t, a, 11, 200)
	tunnelSend(t, pb, rtspwire.Request("OPTIONS", url, 22, nil, ""))
	tunnelResponse(t, b, 22, 200)
	tunnelSend(t, pa, rtspwire.Request("OPTIONS", url, 13, nil, ""))
	tunnelResponse(t, a, 13, 200)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	tunnelSend(t, pa, rtspwire.Request("TEARDOWN", url, 14, nil, ""))
	tunnelResponse(t, a, 14, 200)
	// 官方的 TEARDOWN 可能在另一个事件线程处理，POST 最迟由握手期限回收。
	tunnelEOF(t, pa)
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	fresh := tunnelOK(t, tunnelDial(t, addr, "GET", "a", ""))
	tunnelOK(t, tunnelDial(t, addr, "POST", "a", first))
	tunnelResponse(t, fresh, 11, 200)
}

// TestRTSPTunnelIdle 使用比保活更短的握手期限，检查未配对和只完成 HTTP 握手的连接都会释放。
func TestRTSPTunnelIdle(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{{Section: "rtsp", Key: "handshakeSecond", Value: "1"}}})
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	lone := tunnelOK(t, tunnelDial(t, addr, "GET", "waiting", ""))
	get := tunnelOK(t, tunnelDial(t, addr, "GET", "idle", ""))
	post := tunnelOK(t, tunnelDial(t, addr, "POST", "idle", ""))
	start := time.Now()
	tunnelEOF(t, lone)
	tunnelEOF(t, get)
	tunnelEOF(t, post)
	t.Logf("空闲握手释放耗时 %v", time.Since(start))
	tunnelEOF(t, tunnelDial(t, addr, "POST", "waiting", ""))
}

// TestRTSPTunnelAuth 固定真实认证域和密码，缺少凭证时先质询，错误密码必须拒绝并释放 GET。
func TestRTSPTunnelAuth(t *testing.T) {
	h := harness.StartHookServer(t)
	authCase{}.setReplies(h, false)
	addr := authServer(t, h, "1")
	get := tunnelOK(t, tunnelDial(t, addr, "GET", "auth", ""))
	post := tunnelOK(t, tunnelDial(t, addr, "POST", "auth", ""))
	url := "rtsp://" + addr + tunnelPath
	for i, hdr := range [][][2]string{nil, {{"Authorization", "Basic dXNlcjp4eA=="}}} {
		tunnelSend(t, post, rtspwire.Request("DESCRIBE", url, i+1, hdr, ""))
		r := tunnelResponse(t, get, i+1, 401)
		if got, ok := r.Header("WWW-Authenticate"); !ok || got != "Basic realm=\"zlm_realm\"" || r.Body != "" {
			t.Fatalf("质询错误 %+v", r)
		}
	}
	tunnelEOF(t, get)
	calls := authCalls(t, h.Records())
	if len(calls) != 2 || calls[0].Path != authHookPath+"on_rtsp_realm" || calls[1].Path != authHookPath+"on_rtsp_auth" || calls[1].Body["user_name"] != "user" {
		t.Fatalf("鉴权调用不符 %+v", calls)
	}
	if err := post.Write([]byte(base64.StdEncoding.EncodeToString(rtspwire.Request("OPTIONS", url, 3, nil, "")))); err != nil {
		t.Fatal(err)
	}
	tunnelEOF(t, post)
}

// tunnelPlay 按真实播放器顺序取得会话和视频轨，逐步检查解码所需的信令结果。
func tunnelPlay(t *testing.T, addr string) (*rtspwire.Client, *rtspwire.Client) {
	t.Helper()
	get := tunnelOK(t, tunnelDial(t, addr, "GET", "live", ""))
	post := tunnelOK(t, tunnelDial(t, addr, "POST", "live", ""))
	url := "rtsp://" + addr + tunnelPath
	tunnelSend(t, post, rtspwire.Request("OPTIONS", url, 1, nil, ""))
	tunnelResponse(t, get, 1, 200)
	tunnelSend(t, post, rtspwire.Request("DESCRIBE", url, 2, [][2]string{{"Authorization", "Basic dXNlcjpwdw=="}}, ""))
	desc := tunnelResponse(t, get, 2, 200)
	if !strings.Contains(desc.Body, "H264/90000") || !strings.Contains(desc.Body, "m=audio") {
		t.Fatal(desc.Body)
	}
	setup := [][2]string{{"Transport", "RTP/AVP/TCP;unicast;interleaved=0-1"}}
	tunnelSend(t, post, rtspwire.Request("SETUP", url+"/streamid=0", 3, setup, ""))
	r := tunnelResponse(t, get, 3, 200)
	session, hasSession := r.Header("Session")
	id, _, _ := strings.Cut(session, ";")
	transport, hasTransport := r.Header("Transport")
	if !hasSession || !hasTransport || id == "" || !strings.Contains(transport, "interleaved=0-1") {
		t.Fatalf("轨道协商错误 %+v", r)
	}
	tunnelSend(t, post, rtspwire.Request("PLAY", url, 4, [][2]string{{"Session", id}}, ""))
	tunnelResponse(t, get, 4, 200)
	return get, post
}

// probeTunnel 用独立 FFmpeg 客户端走完整 HTTP 隧道并解码一秒，核对双轨参数和有效帧。
func probeTunnel(t *testing.T, url string) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-rtsp_transport", "http", "-analyzeduration", "1000000", "-read_intervals", "%+1", "-count_frames", "-show_entries", "stream=codec_name,width,height,sample_rate,nb_read_frames", "-of", "compact", url).CombinedOutput()
	t.Logf("隧道解码 1 秒 %s", out)
	if err != nil || !strings.Contains(string(out), "codec_name=h264|width=320|height=240") || !strings.Contains(string(out), "codec_name=aac|sample_rate=44100") || len(regexp.MustCompile(`nb_read_frames=[1-9][0-9]*`).FindAll(out, -1)) != 2 {
		t.Fatalf("隧道双轨解码失败 %v", err)
	}
}

// 允许超长：真实推流、鉴权和两个客户端的读者数必须在同一服务上依次检查。
// TestRTSPTunnelLive 让慢读者和解码客户端同时收流，POST 断开后 GET 仍应持续播放，GET 关闭后读者应清零。
func TestRTSPTunnelLive(t *testing.T) {
	harness.RequireFFmpeg(t)
	hooks := harness.StartHookServer(t)
	authCase{}.setReplies(hooks, false)
	srv := harness.StartServer(t, harness.StartOptions{Hook: hooks, HookNames: []string{"on_rtsp_realm", "on_rtsp_auth"}, ExtraOverlays: []harness.ConfigOverlay{
		{Section: "rtsp", Key: "authBasic", Value: "1"},
		{Section: "rtsp", Key: "keepAliveSecond", Value: "1"},
		{Section: "protocol", Key: "continue_push_ms", Value: "0"},
	}})
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	url := "rtsp://" + addr + tunnelPath
	push, err := harness.PushRTSP(t.Context(), url, harness.StreamSpec{Video: "h264", Audio: "aac", FPS: 25}, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := push.Stop(); err != nil {
			t.Errorf("推流失败 %v %s", err, push.Logs())
		}
	}()
	if ok, tracks := waitMediaInfoTracks(srv, "http137"); !ok || len(tracks) != 2 {
		t.Fatalf("双轨未登记 %s", push.Logs())
	}
	q := []string{"schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", "http137"}
	get, post := tunnelPlay(t, addr)
	if calls := authCalls(t, hooks.Records()); len(calls) != 2 || calls[1].Path != authHookPath+"on_rtsp_auth" {
		t.Fatalf("播放鉴权回调不符 %+v", calls)
	}
	if err := post.Close(); err != nil {
		t.Fatal(err)
	}
	probeTunnel(t, "rtsp://user:pw@"+addr+tunnelPath)
	shellWaitFor(t, "只剩慢读者", func() bool { return shellAPI(t, srv, "getMediaInfo", q...)["readerCount"] == float64(1) })
	checkTunnelFrames(t, get)
	if err := get.Close(); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "读者清零", func() bool { return shellAPI(t, srv, "getMediaInfo", q...)["readerCount"] == float64(0) })
	if err := push.Stop(); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "推流注销", func() bool { return shellAPI(t, srv, "isMediaOnline", q...)["online"] == false })
}

// checkTunnelFrames 连续观察两个保活周期，确认读完积压数据后仍然有新的视频帧。
func checkTunnelFrames(t *testing.T, get *rtspwire.Client) {
	t.Helper()
	start := time.Now()
	for time.Since(start) < tunnelWait {
		f, err := get.ReadFrame(tunnelWait)
		if err != nil {
			t.Fatal(err)
		}
		if f.Channel == 0 && len(f.Data) > 12 && time.Since(start) >= 2*time.Second {
			return
		}
	}
	t.Fatal("跨过保活周期后没有收到视频 RTP")
}
