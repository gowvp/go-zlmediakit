package conformance

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestPusherProxyPeer 单独启动官方接收端，由真实断流触发重推，避免同进程回环掩盖断线问题。
// 允许超长：两个进程共用同一个输入和接收端 Hook，必须先断开目标再断开输入。
func TestPusherProxyPeer(t *testing.T) {
	harness.RequireFFmpeg(t)
	local := harness.StartServer(t, harness.StartOptions{})
	t.Setenv("ZLM_TARGET", "oracle")
	hook := harness.StartHookServer(t)
	peer := harness.StartServer(t, harness.StartOptions{Hook: hook, HookNames: []string{"on_publish"}})
	host := "127.0.0.1"
	if local.Target() == harness.TargetOracle {
		host = "host.docker.internal"
	}
	src, err := harness.PushRTMP(t.Context(), "rtmp://"+harness.ServerAddr(local, local.Ports().RTMP)+"/live/peer9", harness.StreamSpec{Video: "h264", Audio: "aac", FPS: 25})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := src.Stop(); err != nil {
			t.Errorf("关闭输入 %v", err)
		}
	}()
	if ok, tracks := waitMediaInfoTracks(local, "peer9"); !ok || len(tracks) != 2 {
		t.Fatalf("没有输入 %s", src.Logs())
	}
	for i, proto := range []string{"rtmp", "rtsp"} {
		port := peer.Ports().RTSP
		if proto == "rtmp" {
			port = peer.Ports().RTMP
		}
		stream := "remote9" + strconv.Itoa(i)
		dst := fmt.Sprintf("%s://%s:%d/live/%s", proto, host, port, stream)
		res := shellAPI(t, local, pusherAdd, "schema", proto, "vhost", pusherVhost, "app", "live", "stream", "peer9", "dst_url", dst, "retry_count", strconv.Itoa(1-i))
		if res["code"] != float64(0) {
			t.Fatalf("添加失败 %v", res)
		}
		if ok, tr := waitMediaInfoTracks(peer, stream); !ok || len(tr) != 2 {
			t.Fatalf("接收轨道 %v", tr)
		}
		probeLive(t, "rtsp://"+harness.ServerAddr(peer, peer.Ports().RTSP)+"/live/"+stream, "tcp")
		if data := shellAPI(t, peer, "getMediaList", "app", "live", "schema", proto, "stream", stream)["data"]; data == nil {
			t.Fatalf("远端没有 %s", stream)
		}
	}
	if calls, err := hook.WaitFor("/index/hook/on_publish", 2, 5*time.Second); err != nil || len(calls) != 2 {
		t.Fatalf("应收到两次发布 %v %v", len(calls), err)
	}
	for i, proto := range []string{"rtmp", "rtsp"} {
		result := shellAPI(t, peer, "close_stream", "schema", proto, "vhost", pusherVhost, "app", "live", "stream", "remote9"+strconv.Itoa(i), "force", "1")
		if result["code"] != float64(0) {
			t.Fatalf("关流 %v", result)
		}
	}
	if _, err := hook.WaitFor("/index/hook/on_publish", 3, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "只剩一次重推成功的 RTMP 任务", func() bool {
		items, ok := shellAPI(t, local, pusherList)["data"].([]any)
		if !ok || len(items) != 1 {
			return false
		}
		item, ok := items[0].(map[string]any)
		return ok && item["status"] == float64(0) && item["rePublishCount"] == float64(1)
	})
	if err := src.Stop(); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "输入断开后清空任务", func() bool { return shellAPI(t, local, pusherList)["data"] == nil })
}

// TestPusherProxyNativeRTSP 验证原生 RTSP 输入能直接复用 RTP 包，源关闭后转推自动退出。
func TestPusherProxyNativeRTSP(t *testing.T) {
	harness.RequireFFmpeg(t)
	s := harness.StartServer(t, harness.StartOptions{})
	base := "rtsp://" + harness.ServerAddr(s, s.Ports().RTSP) + "/live/"
	src, err := harness.PushRTSP(t.Context(), base+"native9", harness.StreamSpec{Video: "h264", Audio: "aac", FPS: 25}, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := src.Stop(); err != nil {
			t.Errorf("关闭 RTSP 输入 %v", err)
		}
	}()
	if ok, tr := waitMediaInfoTracks(s, "native9"); !ok || len(tr) != 2 {
		t.Fatalf("源未就绪 %s", src.Logs())
	}
	res := shellAPI(t, s, pusherAdd, "schema", "rtsp", "vhost", pusherVhost, "app", "live", "stream", "native9", "dst_url", base+"native9out", "rtp_type", "1")
	if res["code"] != float64(0) {
		t.Fatalf("UDP 转推未建立 %v", res)
	}
	if ok, tr := waitMediaInfoTracks(s, "native9out"); !ok || len(tr) != 2 {
		t.Fatalf("接收轨道 %v", tr)
	}
	probeLive(t, base+"native9out", "tcp")
	if err := src.Stop(); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "原生 RTSP 源关闭后注销任务", func() bool { return shellAPI(t, s, pusherList)["data"] == nil })
}
