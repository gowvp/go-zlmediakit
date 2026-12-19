package conformance

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// proxyCamera 使用真实编码器和独立的源流名，保证播放端不能误读摄像头原流。
func proxyCamera(t *testing.T, srv harness.Server, scheme string) (string, *harness.Pusher) {
	t.Helper()
	spec := harness.StreamSpec{Video: "h264", Audio: "aac", Width: 320, Height: 240, FPS: 15}
	port := srv.Ports().RTMP
	if scheme == "rtsp" {
		port = srv.Ports().RTSP
	}
	stream := "camera" + scheme
	raw := scheme + "://" + harness.ServerAddr(srv, port) + "/live/" + stream
	var p *harness.Pusher
	var err error
	if scheme == "rtsp" {
		p, err = harness.PushRTSP(t.Context(), raw, spec, "tcp")
	} else {
		p, err = harness.PushRTMP(t.Context(), raw, spec)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = p.Stop() // 尽力清理：关闭本用例启动的推流进程
	})
	shellWaitFor(t, "摄像头双轨就绪", func() bool {
		m := shellAPI(t, srv, "getMediaInfo", "schema", scheme, "vhost", "__defaultVhost__", "app", "live", "stream", stream)
		tracks, _ := m["tracks"].([]any)
		return len(tracks) == 2
	})
	return raw, p
}

// proxyDecode 读取实际 I 帧，避免只有轨道头或空媒体环也能通过测试。
func proxyDecode(t *testing.T, srv harness.Server, stream string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	raw := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/" + stream
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-analyzeduration", "500000", "-read_intervals", "%+1", "-select_streams", "v", "-show_entries", "frame=pict_type,width,height", "-of", "csv=p=0", raw)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "320,240,I") {
		t.Fatalf("代理无法解码 %s: %v %s", stream, err, out)
	}
}

// TestStreamProxy_live 在同一台服务上推入两种真实媒体，再通过代理名称解码并确认删除生效。
func TestStreamProxy_live(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestStreamProxy_live", NeedsLocal: true, Mutates: "发布摄像头源，创建并删除拉流代理"})
	for _, scheme := range []string{"rtsp", "rtmp"} {
		c.Doc(scheme+" 代理拉流并解码", func(srv harness.Server) (any, error) {
			raw, camera := proxyCamera(t, srv, scheme)
			dst := "relay" + scheme
			key := "__defaultVhost__/live/" + dst
			add := shellAPI(t, srv, "addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", dst, "url", raw, "enable_hls", "0")
			if add["code"] != float64(0) {
				return nil, fmt.Errorf("添加失败 %v，摄像头日志 %s", add, camera.Logs())
			}
			shellWaitFor(t, "代理登记 RTMP", func() bool { return streamOnline(srv, dst) })
			proxyDecode(t, srv, dst)
			info := shellAPI(t, srv, "getMediaInfo", "schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", dst)
			tracks, _ := info["tracks"].([]any)
			if len(tracks) != 2 {
				return nil, fmt.Errorf("代理轨道 %v", tracks)
			}
			status := shellAPI(t, srv, "getProxyInfo", "key", key)
			t.Logf("%s 已解码 I 帧，详情 %v", scheme, status)
			del := shellAPI(t, srv, "delStreamProxy", "key", key)
			shellWaitFor(t, "删除后注销", func() bool { return !streamOnline(srv, dst) })
			return map[string]any{"add": add, "del": del, "origin": info["originTypeStr"], "tracks": len(tracks)}, nil
		})
	}
}

// TestStreamProxyReconnect 关掉续推保留时间，验证断线注销和恢复后能从原代理名称继续解码。
func TestStreamProxyReconnect(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{{Section: "protocol", Key: "continue_push_ms", Value: "0"}}})
	raw, p := proxyCamera(t, srv, "rtmp")
	const dst = "restore"
	const key = "__defaultVhost__/live/restore"
	add := shellAPI(t, srv, "addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", dst, "url", raw, "enable_hls", "0")
	if add["code"] != float64(0) {
		t.Fatal(add)
	}
	shellWaitFor(t, "代理上线", func() bool { return streamOnline(srv, dst) })
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "断流注销", func() bool { return !streamOnline(srv, dst) && !streamOnline(srv, "camerartmp") })
	proxyCamera(t, srv, "rtmp")
	shellWaitFor(t, "重试上线", func() bool { return streamOnline(srv, dst) })
	proxyDecode(t, srv, dst)
	status := shellAPI(t, srv, "getProxyInfo", "key", key)
	data, _ := status["data"].(map[string]any)
	if data["rePullCount"] != float64(1) || data["status_str"] != "playing" {
		t.Fatal(status)
	}
	if del := shellAPI(t, srv, "delStreamProxy", "key", key); del["code"] != float64(0) {
		t.Fatal(del)
	}
}
