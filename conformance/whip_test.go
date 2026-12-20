package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	pion "github.com/pion/webrtc/v4"
)

const (
	// whipURL 和 whepURL 使用同一个应用，方便按流名查看媒体源。
	whipURL = "/index/api/whip?app=live&stream="
	whepURL = "/index/api/whep?app=live&stream="
	// whipPublish 和 whipChanged 是推流鉴权与流状态回调路径。
	whipPublish = "/index/hook/on_publish"
	whipChanged = "/index/hook/on_stream_changed"
)

// whipCase 使用同端口的 UDP 和 TCP，容器需要公布宿主机可访问的回环地址。
func whipCase(t *testing.T) (*harness.Case, *harness.HookServer) {
	t.Helper()
	h := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "创建 WebRTC 推拉流会话", Start: harness.StartOptions{
		Hook: h, HookNames: []string{"on_publish", "on_stream_changed"},
		ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1")},
	}})
	return c, h
}

// whipOffer 根据真实音视频发送端生成合法的 SDP，测试只协商时不会发送媒体。
func whipOffer(t *testing.T) string {
	t.Helper()
	pc, err := pion.NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close() // 尽力清理：只保留协商用的 SDP
	if _, err := pc.AddTransceiverFromKind(pion.RTPCodecTypeVideo, pion.RTPTransceiverInit{Direction: pion.RTPTransceiverDirectionSendonly}); err != nil {
		t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	return rtcOrderExtmaps(offer.SDP)
}

// whipRequest 保留真实状态码、正文和 Location，删除请求使用服务端下发的地址。
func whipRequest(t *testing.T, addr, offer string) (int, string, string) {
	t.Helper()
	method := http.MethodPost
	if offer == "" {
		method = http.MethodDelete
	}
	req, err := http.NewRequestWithContext(t.Context(), method, addr, strings.NewReader(offer))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/sdp")
	resp, err := (&http.Client{Timeout: rtcDeadline}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() // 尽力清理：释放响应流
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode == http.StatusCreated && resp.Header.Get("Content-Type") != "application/sdp" {
		t.Fatal(resp.Header)
	}
	return resp.StatusCode, string(b), resp.Header.Get("Location")
}

// whipDoc 记录稳定的控制结果；随机会话标识和密码由后续请求校验。
func whipDoc(c *harness.Case, name string, data any) {
	c.Doc(name, func(harness.Server) (any, error) { return data, nil })
}

// TestWHIPReject 让同一条拒绝策略覆盖原生接口和 WHIP，防止只在某一路鉴权。
func TestWHIPReject(t *testing.T) {
	c, h := whipCase(t)
	h.SetHandler(whipPublish, harness.HookHandler{Headers: []harness.Header{hdr("Content-Type", "application/json")}, Body: []byte(`{"code":-1,"msg":"denied"}`)})
	for _, path := range []string{whipURL + "deny", rtcPath + "type=push&app=live&stream=deny"} {
		status, body, location := whipRequest(t, c.Server().HTTPBaseURL()+path, whipOffer(t))
		if (status == 406 && location == "") || !strings.Contains(body, "denied") {
			t.Fatal(status, body)
		}
		whipDoc(c, "reject", []any{status, body})
	}
	hlsMustRecords(t, h, whipPublish, 2)
	hlsMustRecords(t, h, whipChanged, 0)
}

// TestWHIPNative 校验原生推流回答里的真实会话标识，协商成功也不提前登记。
func TestWHIPNative(t *testing.T) {
	c, h := whipCase(t)
	code, b, location := whipRequest(t, c.Server().HTTPBaseURL()+rtcPath+"type=push&app=live&stream=native", whipOffer(t))
	var a struct{ Type, ID, SDP string }
	if location != "" || code != 200 || json.Unmarshal([]byte(b), &a) != nil || a.ID == "" || !strings.Contains(a.SDP, "a=ice-ufrag:"+a.ID+"\r\n") {
		t.Fatal(code, b)
	}
	whipDoc(c, "native", []any{code, a.Type, strings.Contains(a.SDP, "a=recvonly")})
	hlsMustRecords(t, h, whipPublish, 1)
	hlsMustRecords(t, h, whipChanged, 0)
}

// TestWHIPIdle 验证独立的 ICE 凭证和候选顺序，只有协商时不该登记流。
func TestWHIPIdle(t *testing.T) {
	c, h := whipCase(t)
	var previous string
	for _, name := range []string{"idle1", "idle2"} {
		status, answer, loc := whipRequest(t, c.Server().HTTPBaseURL()+whipURL+name, whipOffer(t))
		if status != 201 {
			t.Fatal(status, answer)
		}
		u, err := url.Parse(loc)
		if err != nil {
			t.Fatal(err)
		}
		id := u.Query().Get("id")
		if id == "" || id == previous || u.Query().Get("token") == "" || !strings.Contains(answer, "a=ice-ufrag:"+id+"\r\n") {
			t.Fatal("缺失或重复的会话标识")
		}
		previous = id
		var lines []string
		for _, s := range strings.Split(answer, "\r\n") {
			if strings.HasPrefix(s, "a=candidate:") {
				lines = append(lines, strings.ReplaceAll(s, fmt.Sprintf(" %d ", c.Server().Ports().RTCUDP), " <port> "))
			}
		}
		whipDoc(c, "candidates", lines)
		if list := rtpQuery(t, c, "getMediaList", "app", "live", "stream", name)["data"]; list != nil {
			t.Fatal(list)
		}
		for _, addr := range []string{loc + "bad", loc, loc} {
			code, b, location := whipRequest(t, addr, "")
			if location != "" {
				t.Fatal("删除时不应返回新的会话地址")
			}
			whipDoc(c, "delete", []any{code, b})
		}
	}
	hlsMustRecords(t, h, whipChanged, 0)
}

// whipStart 在相同端口同时推两路真实 H264 和 Opus，限制单线程以保证一帧只有一个视频切片。
func whipStart(t *testing.T, srv harness.Server, name string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*rtcDeadline)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=15", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-c:v", "libx264", "-threads", "1", "-profile:v", "baseline", "-bf", "0", "-g", "15", "-pix_fmt", "yuv420p", "-preset", "ultrafast", "-c:a", "libopus", "-ar", "48000", "-ac", "2", "-t", "9", "-f", "whip", srv.HTTPBaseURL()+whipURL+name)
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

// whipWait 等待注册或注销，不把握手中间态当成最终结果。
func whipWait(t *testing.T, c *harness.Case, name string, count int) {
	t.Helper()
	deadline := time.Now().Add(rtcDeadline)
	prev := -1
	for {
		list, _ := rtpQuery(t, c, "getMediaList", "app", "live", "stream", name)["data"].([]any)
		if len(list) != prev {
			prev = len(list)
			var ss []any
			for _, row := range list {
				ss = append(ss, row.(map[string]any)["schema"])
			}
			t.Log(name, ss)
		}
		if len(list) == count {
			var facts []string
			for _, v := range list {
				m := v.(map[string]any)
				tracks, ok := m["tracks"].([]any)
				if !ok || len(tracks) != 2 {
					t.Fatal(m)
				}
				for _, tr := range tracks {
					facts = append(facts, fmt.Sprint(m["schema"], "/", m["originType"], "/", tr.(map[string]any)["codec_id_name"]))
				}
			}
			slices.Sort(facts)
			whipDoc(c, "sources", facts)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s 期望 %d 条，收到 %d 条", name, count, len(list))
		}
		time.Sleep(hlsPollInterval) // 轮询间隔，直到流状态满足条件或超时
	}
}

// whipRead 让两个入口都读取真实 SRTP 并用 ffprobe 验证视频帧。
func whipRead(t *testing.T, c *harness.Case, path string) {
	t.Helper()
	pc, offer := rtcPeer(t, pion.MimeTypeH264, "")
	r := rtcReceiver{pc, make(chan *pion.TrackRemote, 1)}
	pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { r.track <- tr })
	status, answer, loc := whipRequest(t, c.Server().HTTPBaseURL()+path, offer)
	if strings.HasPrefix(path, rtcPath) {
		var doc struct{ SDP string }
		if status != 200 || json.Unmarshal([]byte(answer), &doc) != nil || doc.SDP == "" {
			t.Fatal(status, answer)
		}
		answer = doc.SDP
	} else if status != 201 || loc == "" {
		t.Fatal(status, answer)
	}
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	rtcCapture(t, r)
	if loc != "" {
		if code, b, location := whipRequest(t, loc, ""); location != "" || code != 200 {
			t.Fatal(code, b)
		}
	}
}

// TestWHIPMedia 对照真实双路的登记、同名冲突、两种播放入口及断开后的回收。
func TestWHIPMedia(t *testing.T) {
	if out, err := exec.Command("ffmpeg", "-hide_banner", "-muxers").CombinedOutput(); err != nil || !bytes.Contains(out, []byte(" whip ")) {
		t.Skip("需要支持 WHIP 的 ffmpeg")
	}
	c, h := whipCase(t)
	// 双路同时发出多条状态通知，允许回调复用长连接以免刚关闭的连接丢失下一条通知。
	h.SetHandler(whipChanged, harness.HookHandler{Headers: []harness.Header{hdr("Content-Type", "application/json")}, Body: []byte(`{"code":0,"msg":"success"}`)})
	first := whipStart(t, c.Server(), "a")
	whipWait(t, c, "a", 5)
	second := whipStart(t, c.Server(), "b")
	whipWait(t, c, "b", 5)
	t.Run("TestWHIPDuplicate", func(t *testing.T) {
		status, b, location := whipRequest(t, c.Server().HTTPBaseURL()+whipURL+"a", whipOffer(t))
		if status != 406 || location == "" {
			t.Fatal(status, b)
		}
		whipDoc(c, "duplicate", []any{status, b})
	})
	whipRead(t, c, whepURL+"a")
	whipRead(t, c, rtcPath+"type=play&app=live&stream=b")
	first()
	second()
	whipWait(t, c, "a", 0)
	whipWait(t, c, "b", 0)
	if _, err := h.WaitFor(whipChanged, 20, 2*rtcDeadline); err != nil {
		t.Fatal(err)
	}
	whipCheckHooks(t, c, h)
}

// whipCheckHooks 按流核对鉴权在先、注册与注销参数一致，不比较两路之间的调度次序。
func whipCheckHooks(t *testing.T, c *harness.Case, h *harness.HookServer) {
	t.Helper()
	params := map[string]string{}
	var events []string
	for _, call := range h.Records() {
		var m map[string]any
		if err := json.Unmarshal(call.Body, &m); err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprint(m["stream"])
		switch call.Path() {
		case whipPublish:
			if m["params"] != "app=live&stream="+name+"&session="+fmt.Sprint(m["id"]) {
				t.Fatal(m)
			}
			if params[name] == "" {
				params[name] = fmt.Sprint(m["params"])
			}
			events = append(events, fmt.Sprint(name, "/", m["schema"], "/", m["originType"]))
		case whipChanged:
			if params[name] == "" || m["params"] != params[name] {
				t.Fatal(m)
			}
			events = append(events, fmt.Sprint(name, "/", m["schema"], "/", m["regist"]))
		}
	}
	slices.Sort(events)
	whipDoc(c, "hooks", events)
}

// TestWHIPRTMP 从同名 RTMP 流无损取出 H264，再解码核对帧数和尺寸，避免只登记流名也算通过。
func TestWHIPRTMP(t *testing.T) {
	if out, err := exec.Command("ffmpeg", "-hide_banner", "-muxers").CombinedOutput(); err != nil || !bytes.Contains(out, []byte(" whip ")) {
		t.Skip("需要支持 WHIP 的 ffmpeg")
	}
	c, h := whipCase(t)
	stop := whipStart(t, c.Server(), "rtmp")
	whipWait(t, c, "rtmp", 5)
	srv := c.Server()
	addr := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/rtmp"
	ctx, cancel := context.WithTimeout(t.Context(), rtcDeadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-analyzeduration", "1200000", "-i", addr,
		"-map", "0:v:0", "-c:v", "copy", "-frames:v", "12", "-f", "h264", "-")
	var log bytes.Buffer
	cmd.Stderr = &log
	video, err := cmd.Output()
	if err != nil {
		t.Fatalf("RTMP 取流失败 %v %s", err, log.String())
	}
	probe := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-count_frames", "-show_entries", "stream=codec_name,width,height,nb_read_frames", "-of", "csv=p=0", "-f", "h264", "-")
	probe.Stdin = bytes.NewReader(video)
	out, err := probe.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "h264,320,240,12" {
		t.Fatalf("H264 解码失败 %v %s", err, out)
	}
	whipDoc(c, "video", strings.TrimSpace(string(out)))
	stop()
	whipWait(t, c, "rtmp", 0)
	hlsMustRecords(t, h, whipPublish, 1)
}
