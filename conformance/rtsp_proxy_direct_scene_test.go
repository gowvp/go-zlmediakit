package conformance

import (
	"fmt"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// proxyRealMinPackets 是判断一条轨道「已有包」前每条轨道至少要收到的包数。
	proxyRealMinPackets = 10
	// proxyRealPoll 是轮询接口和收包数的间隔，是否到位由内容判断，上面有总时限。
	proxyRealPoll = 100 * time.Millisecond
	// proxyRealShort 是只观察一件事「会不会发生」时的等待上限：超过它还没发生就记为没发生。
	proxyRealShort = 8 * time.Second
)

// proxyRealScene 是一次完整过程的上下文：服务端、Hook 接收器、上游推流和各个观看端。
type proxyRealScene struct {
	t      *testing.T
	srv    harness.Server
	hs     *harness.HookServer
	addr   string
	in     proxyRealInput
	pusher *harness.Pusher
	want   int // 上游输入的轨道数
}

// startProxyRealScene 启动服务（按 direct 设置 rtsp.directProxy）并用真实编码器推上游流，等上游轨道齐全。
func startProxyRealScene(t *testing.T, in proxyRealInput, direct string) *proxyRealScene {
	t.Helper()
	hs := harness.StartHookServer(t)
	srv := harness.StartServer(t, harness.StartOptions{Hook: hs, HookNames: []string{"on_publish", "on_play", "on_stream_changed"}, ExtraOverlays: []harness.ConfigOverlay{
		{Section: "protocol", Key: "add_mute_audio", Value: "0"},
		{Section: "rtsp", Key: "directProxy", Value: direct},
		{Section: "general", Key: "streamNoneReaderDelayMS", Value: proxyRealNoneReaderMS},
	}})
	s := &proxyRealScene{t: t, srv: srv, hs: hs, addr: harness.ServerAddr(srv, srv.Ports().RTSP), in: in}
	for _, on := range []bool{in.spec.Video != "", in.spec.Audio != ""} {
		if on {
			s.want++
		}
	}
	s.pushUpstream()
	return s
}

// pushUpstream 启动（或重启）上游推流，等到 camera 的轨道齐全。
func (s *proxyRealScene) pushUpstream() {
	s.t.Helper()
	p, err := harness.PushRTSP(s.t.Context(), "rtsp://"+s.addr+"/live/camera", s.in.spec, "tcp")
	if err != nil {
		s.t.Fatal(err)
	}
	s.pusher = p
	s.t.Cleanup(func() { _ = p.Stop() }) // 尽力清理：用例结束时结束推流进程
	proxyRealWaitTracks(s.t, s.srv, "上游轨道齐全", "camera", s.want)
}

// url 返回某路流在指定协议下的播放地址。
func (s *proxyRealScene) url(scheme, stream string) string {
	switch scheme {
	case "rtmp":
		return "rtmp://" + harness.ServerAddr(s.srv, s.srv.Ports().RTMP) + "/live/" + stream
	case "hls":
		return "http://" + harness.ServerAddr(s.srv, s.srv.Ports().HTTP) + "/live/" + stream + "/hls.m3u8"
	}
	return "rtsp://" + s.addr + "/live/" + stream
}

// addProxy 让服务端把上游流拉成 stream，返回接口的 code、msg 和 key。
func (s *proxyRealScene) addProxy(stream string, extra ...string) (code any, msg any, key string) {
	s.t.Helper()
	res := s.addProxyRes(stream, extra...)
	if data, ok := res["data"].(map[string]any); ok {
		key, _ = data["key"].(string)
	}
	return res["code"], res["msg"], key
}

// addProxyRes 调用 addStreamProxy 并原样返回响应，只关心 code 和 msg 的调用方直接用它。
func (s *proxyRealScene) addProxyRes(stream string, extra ...string) map[string]any {
	s.t.Helper()
	kv := append([]string{"vhost", "__defaultVhost__", "app", "live", "stream", stream, "url", s.url("rtsp", "camera"), "rtp_type", "0", "enable_hls", "1", "enable_mp4", "0"}, extra...)
	return shellAPI(s.t, s.srv, "addStreamProxy", kv...)
}

// waitCond 在 limit 内轮询条件，返回是否成立；不成立不算失败，由调用方把结果记进金样。
func waitCond(limit time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(limit)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(proxyRealPoll) // 轮询间隔，不是等结果：是否到位由 cond 判断，上面有总时限
	}
}

// ready 等观看端的每条轨道都至少收到 proxyRealMinPackets 个包，返回是否达成。
func (v *proxyRealViewer) ready(limit time.Duration) bool {
	return waitCond(limit, func() bool {
		for _, codec := range v.codecs {
			if len(v.packets(codec)) < proxyRealMinPackets {
				return false
			}
		}
		return len(v.codecs) > 0
	})
}

// settleUpstream 等上游录制端比刚才多收一批包，保证它收到的包覆盖了观看端已经收到的包。
func settleUpstream(up *proxyRealViewer) {
	before := map[string]int{}
	for _, codec := range up.codecs {
		before[codec] = len(up.packets(codec))
	}
	waitCond(proxyRealShort, func() bool {
		for _, codec := range up.codecs {
			if len(up.packets(codec)) < before[codec]+proxyRealMinPackets {
				return false
			}
		}
		return true
	})
}

// facts 取一个观看端相对于上游录制端的事实，先等上游录制端追上。
func (s *proxyRealScene) facts(v, up *proxyRealViewer) proxyRealFacts {
	v.ready(proxyRealShort)
	settleUpstream(up)
	return proxyRealSummarize(v, up)
}

// viewerCount 返回某路流 rtsp 输出的观看者数量，取 getMediaList 里该输出的 readerCount。
// 不用 getMediaPlayerList，是因为按协议列出 RTSP 观看者由 ZLM-145 负责，本卡只关心观看端进出对计数的影响。
func (s *proxyRealScene) viewerCount(stream string) int {
	res := shellAPI(s.t, s.srv, "getMediaList", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", stream)
	list, _ := res["data"].([]any)
	for _, item := range list {
		if m, _ := item.(map[string]any); m["schema"] == "rtsp" {
			n, _ := m["readerCount"].(float64)
			return int(n)
		}
	}
	return 0
}

// waitViewers 等某路流的 rtsp 观看者数量变成 n，返回是否达成。
func (s *proxyRealScene) waitViewers(stream string, n int) bool {
	return waitCond(proxyRealShort, func() bool { return s.viewerCount(stream) == n })
}

// TestRTSPProxyDirectSource 对同一份真实编码输入分别打开、关闭 rtsp.directProxy，逐项比较代理流：
// SDP 轨道、同步源、负载与上游是否逐包相同、起播是否落在关键帧、ffprobe 对 RTSP/RTMP/HLS 的实际解码、
// 登记与回调次数、上游短断重连、观看者先后退出、主动删除和无人观看后的自动关闭。
// 官方版和 Go 版各跑一遍，金样必须一致。
func TestRTSPProxyDirectSource(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, in := range proxyRealInputs() {
		for _, direct := range []string{"1", "0"} {
			t.Run(fmt.Sprintf("%s_direct%s", in.name, direct), func(t *testing.T) {
				proxyRealGolden(t, in.name+"_direct"+direct, runProxyRealScene(t, in, direct))
			})
		}
	}
}

// TestRTSPProxyDirectAutoClose 在独立的服务上记录 auto_close=1 的代理：两个观看端先后退出，最后一个退出后流被自动关闭。
// 单独成用例是因为官方版在同一进程里连续做完删除、重新添加后再添加 auto_close 代理，偶尔会让 addStreamProxy 迟迟不回，
// 那是官方版自己的不稳定，不属于本用例要对照的行为。
func TestRTSPProxyDirectAutoClose(t *testing.T) {
	harness.RequireFFmpeg(t)
	in := proxyRealInputs()[2]
	for _, direct := range []string{"1", "0"} {
		t.Run("direct"+direct, func(t *testing.T) {
			s := startProxyRealScene(t, in, direct)
			out := map[string]any{}
			s.observeAutoClose(out)
			proxyRealGolden(t, "autoclose_direct"+direct, out)
		})
	}
}

// runProxyRealScene 按固定顺序执行一整套观察，返回金样内容。
func runProxyRealScene(t *testing.T, in proxyRealInput, direct string) map[string]any {
	s := startProxyRealScene(t, in, direct)
	out := map[string]any{}
	up := proxyRealPlay(t, s.addr, s.url("rtsp", "camera"))
	code, msg, key := s.addProxy("relay")
	out["add"] = map[string]any{"code": code, "msg": msg}
	if code != float64(0) {
		return out
	}
	out["online"] = waitCond(proxyRealWait, func() bool { return len(proxyRealTracks(t, s.srv, "relay")) > 0 })
	out["tracks"] = proxyRealTracks(t, s.srv, "relay")
	s.observePlayback(out, up)
	s.observeReconnect(out)
	s.observeLifecycle(out, key)
	return out
}

// observePlayback 记录两个观看端的事实、实际解码和登记回调。
func (s *proxyRealScene) observePlayback(out map[string]any, up *proxyRealViewer) {
	a := proxyRealPlay(s.t, s.addr, s.url("rtsp", "relay"))
	b := proxyRealPlay(s.t, s.addr, s.url("rtsp", "relay"))
	out["viewer_a"], out["viewer_b"] = s.facts(a, up), s.facts(b, up)
	out["viewers_listed"] = s.waitViewers("relay", 2)
	out["decode_rtsp"] = proxyRealProbe(s.t, s.url("rtsp", "relay"), true)
	out["decode_rtmp"] = proxyRealProbe(s.t, s.url("rtmp", "relay"), false)
	waitCond(proxyRealWait, func() bool { return proxyRealOnline(s.t, s.srv, "hls", "relay") })
	out["decode_hls"] = proxyRealProbe(s.t, s.url("hls", "relay"), false)
	out["hooks_playing"] = proxyRealHooksSettled(s.hs, "relay")
	a.Close()
	out["after_a_exit"] = map[string]any{"listed": s.waitViewers("relay", 1), "online": proxyRealOnline(s.t, s.srv, "rtsp", "relay")}
	b.Close()
	out["after_b_exit"] = map[string]any{"listed": s.waitViewers("relay", 0), "online": proxyRealOnline(s.t, s.srv, "rtsp", "relay")}
}

// observeReconnect 结束上游推流再重新推：记录代理流是否掉线、已有观看端是否被断开、重连后能否再次播放并与新上游一致。
func (s *proxyRealScene) observeReconnect(out map[string]any) {
	old := proxyRealPlay(s.t, s.addr, s.url("rtsp", "relay"))
	old.ready(proxyRealShort)
	if err := s.pusher.Stop(); err != nil {
		s.t.Fatal(err)
	}
	rec := map[string]any{}
	rec["dropped"] = waitCond(proxyRealShort, func() bool { return len(proxyRealTracks(s.t, s.srv, "relay")) == 0 })
	rec["old_viewer_closed"] = waitCond(proxyRealShort, old.isClosed)
	s.pushUpstream()
	up := proxyRealPlay(s.t, s.addr, s.url("rtsp", "camera"))
	rec["back"] = waitCond(proxyRealWait, func() bool { return len(proxyRealTracks(s.t, s.srv, "relay")) > 0 })
	rec["online_hls"] = waitCond(proxyRealWait, func() bool { return proxyRealOnline(s.t, s.srv, "hls", "relay") })
	fresh := proxyRealPlay(s.t, s.addr, s.url("rtsp", "relay"))
	rec["viewer"] = s.facts(fresh, up)
	rec["decode_rtsp"] = proxyRealProbe(s.t, s.url("rtsp", "relay"), true)
	rec["hooks"] = proxyRealHooksSettled(s.hs, "relay")
	rec["rtsp_regist"] = proxyRealRegistSequence(s.hs, "relay", "rtsp")
	out["reconnect"] = rec
	fresh.Close()
}

// observeLifecycle 记录主动删除代理后的回收：流下线、重复删除的返回，以及删除后能用同一个 key 重新添加。
func (s *proxyRealScene) observeLifecycle(out map[string]any, key string) {
	life := map[string]any{}
	first := shellAPI(s.t, s.srv, "delStreamProxy", "key", key)
	life["delete"] = map[string]any{"code": first["code"], "flag": proxyRealFlag(first)}
	life["offline"] = waitCond(proxyRealShort, func() bool {
		return !proxyRealOnline(s.t, s.srv, "rtsp", "relay") && !proxyRealOnline(s.t, s.srv, "rtmp", "relay")
	})
	second := shellAPI(s.t, s.srv, "delStreamProxy", "key", key)
	life["delete_again"] = map[string]any{"code": second["code"], "flag": proxyRealFlag(second)}
	again := s.addProxyRes("relay")
	life["re_add"] = map[string]any{"code": again["code"], "msg": again["msg"]}
	life["re_online"] = waitCond(proxyRealWait, func() bool { return len(proxyRealTracks(s.t, s.srv, "relay")) > 0 })
	life["hooks"] = proxyRealHooksSettled(s.hs, "relay")
	out["lifecycle"] = life
}

// proxyRealFlag 取 delStreamProxy 返回里的 data.flag。
func proxyRealFlag(res map[string]any) any {
	if data, ok := res["data"].(map[string]any); ok {
		return data["flag"]
	}
	return nil
}

// observeAutoClose 记录 auto_close=1 的代理：两个观看端先后退出，最后一个退出后流被自动关闭。
func (s *proxyRealScene) observeAutoClose(out map[string]any) {
	rec := map[string]any{}
	rec["add"] = s.addProxyRes("auto", "auto_close", "1")["code"]
	rec["online"] = waitCond(proxyRealWait, func() bool { return len(proxyRealTracks(s.t, s.srv, "auto")) > 0 })
	e := proxyRealPlay(s.t, s.addr, s.url("rtsp", "auto"))
	f := proxyRealPlay(s.t, s.addr, s.url("rtsp", "auto"))
	rec["listed"] = s.waitViewers("auto", 2)
	e.Close()
	rec["after_e_exit"] = map[string]any{"listed": s.waitViewers("auto", 1), "still_online": proxyRealOnline(s.t, s.srv, "rtsp", "auto")}
	f.Close()
	rec["auto_closed"] = waitCond(proxyRealWait, func() bool { return !proxyRealOnline(s.t, s.srv, "rtsp", "auto") })
	out["auto_close"] = rec
}
