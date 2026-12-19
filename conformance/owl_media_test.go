package conformance

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestOwl_Errors 逐项验证缺密钥、错密钥及必填项缺失，WebRTC 走不依赖 api.secret 的原始 SDP 入口。
func TestOwl_Errors(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "仅向隔离进程发送错误请求"})
	rules := snapParamsRules()
	for _, name := range []string{"getServerConfig", "setServerConfig", "restartServer", "addStreamProxy",
		"getMediaList", "close_streams", "openRtpServer", "closeRtpServer", "getSnap", "startRecord", "stopRecord"} {
		for _, secret := range []any{nil, "wrong"} {
			resp := c.HTTP(owlPost(t, name, map[string]any{"secret": secret}), rules...)
			if code, ok := resp.JSONString("code"); !ok || code != "-100" {
				t.Fatalf("%s 未拒绝无效密钥 %s", name, resp.Body)
			}
		}
	}
	for _, req := range []harness.Request{
		owlPost(t, "setServerConfig", map[string]any{"unknown.option": "1"}),
		owlPost(t, "openRtpServer", map[string]any{"port": 0}), owlPost(t, "openRtpServer", map[string]any{"stream_id": "missing"}),
		owlPost(t, "closeRtpServer", nil), owlPost(t, "addStreamProxy", nil), owlPost(t, "getSnap", nil),
		owlPost(t, "startRecord", nil), owlPost(t, "stopRecord", nil),
	} {
		c.HTTP(req, rules...)
	}
	ipPost(c, rtcPath+"app=rtp&stream=rtc18", "application/sdp", rtcInvalid)
	ipPost(c, rtcPath+"type=play&secret=wrong", "application/sdp", rtcInvalid)
}

// TestOwl_RTP 验证动态端口归属和重复开关，避免把关闭不存在的流当成关流成功。
func TestOwl_RTP(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "打开和关闭本地 RTP 收流端口"})
	open := owlPost(t, "openRtpServer", map[string]any{"port": 0, "stream_id": "owl12", "tcp_mode": 0, "ssrc": 0x1818})
	resp := rtpHTTP(c, open, rtpPortRules()...)
	raw, ok := resp.JSONString("port")
	port, err := strconv.Atoi(raw)
	if !ok || err != nil {
		t.Fatalf("未返回有效端口 %s", resp.Body)
	}
	p := c.Server().Ports()
	if port < p.RTPProxyRangeStart || port > p.RTPProxyRangeEnd {
		t.Fatalf("分配的端口 %d 不在预留区间", port)
	}
	c.HTTP(open, snapParamsRules()...)
	for _, want := range []string{"1", "0"} {
		resp := c.HTTP(owlPost(t, "closeRtpServer", map[string]any{"stream_id": "owl12"}), apiCommonRules()...)
		if got, ok := resp.JSONString("hit"); !ok || got != want {
			t.Fatalf("关闭应命中 %s，实际 %s", want, resp.Body)
		}
	}
}

// owlCheck 确认业务成功，再让测试台用原始 JSON 比对金样，避免首次录制时把错误当成成功。
func owlCheck(t *testing.T, c *harness.Case, req harness.Request) harness.Response {
	t.Helper()
	resp := c.HTTP(req, optionalRules(apiCommonRules())...)
	if code, ok := resp.JSONString("code"); !ok || code != "0" {
		t.Fatalf("%s 请求失败 %s", req.Target, resp.Body)
	}
	return resp
}

// TestOwl_Media 通过真实双轨摄像头走代理、查询、MP4 录制和关闭流程，查询流的身份和轨道以排除空列表。
func TestOwl_Media(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "推流、拉流代理、录制和关闭流"})
	srv := c.Server()
	proxyCamera(t, srv, "rtmp")
	args := []string{"vhost", "__defaultVhost__", "app", "live", "stream", "owl12"}
	req := harness.API("addStreamProxy", append(args, "enable_hls", "0")...)
	req.Target += "&url=rtmp%3A%2F%2F127.0.0.1%3A{{rtmp.port}}%2Flive%2Fcamerartmp"
	owlCheck(t, c, req)
	shellWaitFor(t, "代理上线", func() bool { return streamOnline(srv, "owl12") })
	rec := append(args, "type", "1")
	owlCheck(t, c, harness.API("startRecord", rec...))
	owlCheck(t, c, harness.API("isRecording", rec...))
	proxyDecode(t, srv, "owl12")
	owlCheck(t, c, harness.API("stopRecord", rec...))
	owlCheck(t, c, harness.API("isRecording", rec...))
	q := append(args, "schema", "rtmp")
	owlMediaList(t, c, harness.API("getMediaList", q...))
	owlCheck(t, c, harness.API("close_streams", append(q, "force", "1")...))
	shellWaitFor(t, "代理下线", func() bool { return !streamOnline(srv, "owl12") })
	owlCheck(t, c, harness.API("getMediaList", q...))
	owlCheck(t, c, harness.API("close_streams", q...))
}

// owlMediaList 复用媒体轨道规则核对列表；查询时的统计值按采样时刻变化，轨道和来源必须保持一致。
func owlMediaList(t *testing.T, c *harness.Case, req harness.Request) {
	t.Helper()
	rules := mediaTrackRules(true)
	for i, r := range rules {
		if r.Path == "originSock.identifier" {
			rules[i].Shape = `mediakit::RtmpPlayerImp-[0-9]+`
			rules[i].Reason = "代理播放器的编号按创建顺序分配"
		}
		if r.Path != "" {
			rules[i].Path = "data[0]." + r.Path
		}
	}
	rules = append(rules, harness.Rule{In: harness.InBody, Path: "data[0].originUrl", Equals: "rtmp://127.0.0.1:{{rtmp.port}}/live/camerartmp", Reason: "代理来源使用测试台分配的 RTMP 端口"})
	resp := c.HTTP(req, rules...)
	for field, want := range map[string]string{"local_ip": "127.0.0.1", "peer_ip": "127.0.0.1", "peer_port": strconv.Itoa(c.Server().Ports().RTMP)} {
		if got, ok := resp.JSONString("data[0].originSock." + field); !ok || got != want {
			t.Fatalf("代理来源 %s 应为 %s，实际 %s", field, want, got)
		}
	}
	if stream, ok := resp.JSONString("data[0].stream"); !ok || stream != "owl12" {
		t.Fatalf("代理未出现在媒体列表中 %s", resp.Body)
	}
}

// TestOwl_ClientMedia 按 driver_zlm.go 的参数和 pkg/zlm 的 POST JSON 结构查询、录制并关闭真实代理。
// 客户端的 GetMediaInfo 实际请求 getMediaList 并筛选 RTSP，不能拿同名 RTMP 流代替。
func TestOwl_ClientMedia(t *testing.T) {
	harness.RequireFFmpeg(t)
	overlays := append(harness.FFmpegOverlays(t), hlsOverlay("protocol", "enable_hls", "0"),
		hlsOverlay("protocol", "enable_hls_fmp4", "1"), hlsOverlay("protocol", "enable_ts", "0"), hlsOverlay("protocol", "enable_fmp4", "0"))
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "按客户端的参数拉流、查询、录像、截图和关闭",
		Start: harness.StartOptions{ExtraOverlays: overlays}})
	srv := c.Server()
	owlCheck(t, c, owlPost(t, "getMediaList", nil))
	proxyCamera(t, srv, "rtmp")
	proxy := map[string]any{
		"app": "live", "stream": "owl12", "vhost": "__defaultVhost__", "url": "rtmp://127.0.0.1:{{rtmp.port}}/live/camerartmp",
		"retry_count": 3, "rtp_type": 0, "timeout_sec": 10, "enable_hls_fmp4": true, "enable_audio": true,
		"enable_rtsp": true, "enable_rtmp": true, "add_mute_audio": true, "auto_close": true,
	}
	owlCheck(t, c, owlPost(t, "addStreamProxy", proxy))
	shellWaitFor(t, "代理上线", func() bool { return streamOnline(srv, "owl12") })
	query := owlPost(t, "getMediaList", map[string]any{"vhost": "__defaultVhost__", "schema": "rtsp", "app": "live", "stream": "owl12"})
	rec := map[string]any{"vhost": "__defaultVhost__", "type": 1, "app": "live", "stream": "owl12"}
	owlCheck(t, c, owlPost(t, "startRecord", rec))
	proxyDecode(t, srv, "owl12")
	owlCheck(t, c, owlPost(t, "stopRecord", rec))
	owlMediaList(t, c, query)
	owlClientSnapshot(t, c)
	closeReq := owlPost(t, "close_streams", map[string]any{"app": "live", "stream": "owl12", "force": true})
	owlCheck(t, c, closeReq)
	shellWaitFor(t, "代理下线", func() bool { return !streamOnline(srv, "owl12") })
	owlCheck(t, c, query)
	owlCheck(t, c, closeReq)
}

// owlClientSnapshot 以 ipc.go 中的超时与过期时间对本机 RTSP 地址截图，复用现有规则比对图片格式和尺寸。
func owlClientSnapshot(t *testing.T, c *harness.Case) {
	t.Helper()
	req := owlPost(t, "getSnap", map[string]any{"url": "rtsp://127.0.0.1:{{rtsp.port}}/live/owl12?session=owl12", "timeout_sec": 10, "expire_sec": 15})
	resp := c.HTTPOnUnrecorded(c.DialHTTP(), req)
	headers := make(http.Header)
	for _, h := range resp.Headers {
		headers.Add(h.Name, h.Value)
	}
	image := snapDoc(snapFetched{status: resp.Status, body: resp.Body, header: headers}, snapLogoSum(t))
	if resp.Status != http.StatusOK || image["kind"] != "jpeg" || image["image"] != "320x240" {
		t.Fatalf("RTSP 截图未返回代理画面 %v", image)
	}
	c.Doc("POST getSnap", func(harness.Server) (any, error) {
		return map[string]any{"request": string(req.Body), "response": image}, nil
	})
}
