package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/coder/websocket/wsjson"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// 代理与摄像机使用不同流名，浏览器不能直接读取摄像机。
	previewStream = "preview13"
	previewPage   = "/webrtc/index.html?app=live&stream=" + previewStream + "&type=play"
	// 在页面自己的播放器上读取统计，不替换播放器或 SDP。
	previewStats = `(async () => {
  const v = document.getElementById('video')
  if (!window.player?.pc || !v.videoWidth) return {}
  const report = await player.pc.getStats()
  const r = [...report.values()].find(x => x.type === 'inbound-rtp' && x.kind === 'video')
  const transport = report.get(r?.transportId)
  const pair = report.get(transport?.selectedCandidatePairId)
  const remote = report.get(pair?.remoteCandidateId)
  return {codec:report.get(r?.codecId)?.mimeType, frames:r?.framesDecoded, keys:r?.keyFramesDecoded,
          presented:v.getVideoPlaybackQuality().totalVideoFrames, width:v.videoWidth, height:v.videoHeight,
          state:player.pc.connectionState, address:remote?.address, port:remote?.port, protocol:remote?.protocol}
 })()`
)

// previewSetup 按实际客户端顺序下发并回读配置，第一次端口发生变化时重启，第二次写入应幂等。
func previewSetup(t *testing.T) *harness.Case {
	t.Helper()
	name := t.Name()
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	// 两种官方镜像的版本时间会写入 API 响应头，分别保留金样。
	if target == harness.TargetOracle && harness.OraclePlatform() == "linux/arm64" {
		name += "_arm64"
	}
	c := harness.NewCase(t, harness.CaseOptions{Name: name, NeedsLocal: true, Mutates: "配置独立进程、重启、添加并删除预览代理", Start: harness.StartOptions{
		Hook: harness.StartHookServer(t), ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "port", "0"), hlsOverlay("rtc", "tcpPort", "0")},
	}})
	c.SetVar("rtc.port", "0")
	c.SetVar("rtc.tcpPort", "0")
	owlApplySetup(t, c, true)
	owlApplySetup(t, c, false)
	return c
}

// previewProxy 按业务代理请求传入摄像机地址，结束时检查代理被删除且不影响原流。
func previewProxy(t *testing.T, c *harness.Case) func() {
	t.Helper()
	s := c.Server()
	camera := browserPublish(t, s, "camerartmp", false)
	remove := addPreviewProxy(t, c, "rtmp://127.0.0.1:{{rtmp.port}}/live/camerartmp")
	return func() {
		remove()
		camera()
	}
}

// addPreviewProxy 只切换源协议，保留客户端相同的代理参数、上线与清理检查。
func addPreviewProxy(t *testing.T, c *harness.Case, source string) func() {
	t.Helper()
	s := c.Server()
	args := map[string]any{
		"app": "live", "stream": previewStream, "vhost": "__defaultVhost__", "url": source,
		"retry_count": 3, "rtp_type": 0, "timeout_sec": 10, "enable_hls_fmp4": true, "enable_audio": true, "enable_rtsp": true, "enable_rtmp": true, "add_mute_audio": true, "auto_close": true,
	}
	owlCheck(t, c, owlPost(t, "addStreamProxy", args))
	codecOnline(t, s, previewStream, true)
	return func() {
		owlCheck(t, c, owlPost(t, "delStreamProxy", map[string]any{"key": "__defaultVhost__/live/" + previewStream}))
		codecOnline(t, s, previewStream, false)
		codecOnline(t, s, "camerartmp", true)
	}
}

// previewNavigate 等到演示页真正弹出 HTTP 推流提示后点击确认，避免页面被原生对话框阻塞。
func previewNavigate(t *testing.T, b *rtcChrome, addr string) {
	t.Helper()
	b.call(t, "Page.enable", nil)
	ctx, cancel := context.WithTimeout(t.Context(), chromeTimeout)
	defer cancel()
	b.id++
	req := map[string]any{"id": b.id, "method": "Page.navigate", "params": map[string]any{"url": addr}}
	if err := wsjson.Write(ctx, b.conn, req); err != nil {
		t.Fatal(err)
	}
	// 只消费本次导航到弹窗前的事件，逐条处理，最多等待一次页面超时。
	for {
		var event struct {
			ID     int
			Method string
			Error  json.RawMessage
			Params struct{ Type, Message string }
		}
		if err := wsjson.Read(ctx, b.conn, &event); err != nil {
			t.Fatal("等待演示页 HTTP 提示", err)
		}
		if event.ID == b.id && event.Error != nil {
			t.Fatal("导航失败", string(event.Error))
		}
		if event.Method != "Page.javascriptDialogOpening" {
			continue
		}
		if event.Params.Type != "alert" || !strings.Contains(event.Params.Message, "https") {
			t.Fatal("页面出现非预期对话框")
		}
		b.call(t, "Page.handleJavaScriptDialog", map[string]any{"accept": true})
		return
	}
}

// TestWebRTCPreview 访问随服务发布的原始演示页，实际点击播放，连续解码后截图并确认停止按钮释放播放器。
func TestWebRTCPreview(t *testing.T) {
	chromePath(t)
	harness.RequireFFmpeg(t)
	c := previewSetup(t)
	stop := previewProxy(t, c)
	b := previewBrowser(t, c)
	b.eval(t, `document.querySelector('button[onclick="start()"]').click()`, nil)
	previewFrames(t, c, b)
	previewPicture(t, b)
	b.capture(t, c.Server().Target().String()+"-preview")
	stopPreview(t, b)
	stop()
}

// previewBrowser 使用服务自带的页面和 SDK，让单切片和多切片经过相同的浏览器入口。
func previewBrowser(t *testing.T, c *harness.Case) *rtcChrome {
	t.Helper()
	b := openChrome(t)
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 1440, "height": 900, "deviceScaleFactor": 2, "mobile": false})
	// 只屏蔽外部调试工具，页面和 RTC SDK 都由本轮 MediaServer 提供。
	b.call(t, "Network.enable", nil)
	b.call(t, "Network.setBlockedURLs", map[string]any{"urls": []string{"https://unpkg.com/*"}})
	previewNavigate(t, b, c.Server().HTTPBaseURL()+previewPage)
	shellWaitFor(t, "演示页和 SDK 加载", func() bool {
		var ok bool
		b.eval(t, `document.title==='ZLM RTC demo' && typeof window.ZLMRTCClient?.Endpoint==='function' && document.querySelector('#streamUrl')?.value.endsWith('/index/api/webrtc?app=live&stream=preview13&type=play')`, &ok)
		return ok
	})
	return b
}

// stopPreview 检查停止按钮确实释放了播放对象，重连时不能沿用上一次的画面。
func stopPreview(t *testing.T, b *rtcChrome) {
	t.Helper()
	var stopped bool
	b.eval(t, `(()=>{document.querySelector('button[onclick="stop()"]').click();return !player && !document.getElementById("video").srcObject})()`, &stopped)
	if !stopped {
		t.Fatal("停止后页面仍在播放")
	}
}

// previewPicture 读取 testsrc2 下半部分横向色条，至少要有红、蓝两个区域，防止解码器填充绿屏也算通过。
func previewPicture(t *testing.T, b *rtcChrome) {
	t.Helper()
	var colors struct{ Red, Blue int }
	b.eval(t, `(() => {
  const canvas = document.createElement("canvas")
  canvas.width = 320
  canvas.height = 240
  const ctx = canvas.getContext("2d")
  ctx.drawImage(document.getElementById("video"),0,0)
  const data=ctx.getImageData(0,200,320,1).data
  let red = 0, blue = 0
  // 只检查一条 320 像素的扫描线。
  for (let i=0;i<data.length;i+=4) {
    if (data[i]>data[i+1]+40 && data[i]>data[i+2]+40) red++
    if (data[i+2]>data[i+1]+40 && data[i+2]>data[i]+40) blue++
  }
  return {red,blue}
 })()`, &colors)
	t.Logf("底部色条 %+v", colors)
	if colors.Red < 10 || colors.Blue < 10 {
		t.Fatal("下半部色条不完整")
	}
}

// previewFrames 在两次显示进度之间检查解码帧增长和候选地址，排除只展示首帧或连接到其他端口。
func previewFrames(t *testing.T, c *harness.Case, b *rtcChrome) {
	t.Helper()
	var cur struct {
		chromeStats
		Port              int
		Address, Protocol string
	}
	first := 0
	shellWaitFor(t, "浏览器解码", func() bool {
		b.eval(t, previewStats, &cur)
		if cur.Presented > 0 && first == 0 {
			first = cur.Frames
		}
		return first > 0 && cur.Frames-first >= chromeMinFrames && cur.Presented >= chromeMinFrames
	})
	t.Logf("实际预览 %+v", cur)
	if cur.State != "connected" || cur.Width != 320 || cur.Height != 240 || cur.Codec != "video/H264" || cur.Keys < 1 || cur.Address != "127.0.0.1" || cur.Port != c.Server().Ports().RTCUDP || cur.Protocol != "udp" {
		t.Fatal("解码内容或 ICE 地址不符")
	}
	whipDoc(c, "preview", []string{cur.Codec, fmt.Sprintf("%dx%d", cur.Width, cur.Height), cur.Address, cur.Protocol})
}
