package conformance

import (
	"context"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// 流名和首个请求沿用无包反例，只有重试用例多允许一次重连。
	udpProxyName = "none27"
	udpProxyKey  = pusherVhost + "/live/" + udpProxyName
	// 回环握手应立即返回。迟到包专门越过库默认的 3 秒首包期限。
	udpHandshakeLimit = time.Second
	udpFirstDelay     = 3500 * time.Millisecond
	// 官方在 5 秒回收。轮询和 Docker 调度允许小幅偏差，不能等到 7 秒握手超时。
	udpSilentMin = 4800 * time.Millisecond
	udpSilentMax = 6200 * time.Millisecond
	// 官方每半个接收时限检查一次，恰好五秒时会再检查一次。
	udpCheckPeriod = 2500 * time.Millisecond
	// 首次重试的目标间隔是两秒，留出 API 采样偏差。
	udpRetryMin = 1700 * time.Millisecond
	udpRetryMax = 2600 * time.Millisecond
	// 迟到三秒半后到观察结束还有四秒，按十帧每秒至少应收三十帧。
	udpMinFrames = 30
	// 在一秒解码窗口至少验证五张独立画面。
	udpDecodeFrames = 5
	// 持续送包要跨过握手和无包超时，验证两个定时器不会误杀活跃代理。
	udpLiveWindow = 7500 * time.Millisecond
)

// TestRTSPProxyUDPReady 把协商、媒体到达与注销分开检查，防止只匹配了添加接口的返回值。
func TestRTSPProxyUDPReady(t *testing.T) {
	harness.RequireFFmpeg(t)
	clip := makeRemoteClip(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "添加、查询并删除 UDP 拉流代理"})
	for _, scene := range []string{"describe", "transport", "play", "silent", "delete", "retry", "delayed", "live"} {
		c.Doc(scene, func(srv harness.Server) (any, error) {
			t.Logf("UDP 场景 %s", scene)
			p := newUDPPeer(t, srv, clip, scene)
			return checkUDPProxy(t, srv, p, scene), nil
		})
	}
}

// 允许超长：用同一个 key 和地址依次验证添加、状态和删除，把各个阶段放在同一份金样里。
// checkUDPProxy 沿用同一套参数和检查顺序，金样记录接口应答和完整的 RTSP 命令序列。
func checkUDPProxy(t *testing.T, srv harness.Server, p *udpPeer, scene string) map[string]any {
	t.Helper()
	retries := "0"
	if scene == "retry" {
		retries = "1"
	}
	args := []string{"app", "live", "stream", udpProxyName, "vhost", pusherVhost, "url", p.raw, "rtp_type", "1", "timeout_sec", "7", "retry_count", retries}
	begin := time.Now()
	add := shellAPI(t, srv, "addStreamProxy", args...)
	d := time.Since(begin)
	info := shellAPI(t, srv, "getProxyInfo", "key", udpProxyKey)
	t.Logf("add=%v 耗时=%s 首查=%v", add, d, info)
	got := map[string]any{"add": add, "first": info}
	if scene == "describe" || scene == "transport" || scene == "play" {
		if add["code"] != float64(-1) {
			t.Fatal(add)
		}
	} else {
		if d > udpHandshakeLimit || add["code"] != float64(0) {
			t.Fatalf("协商成功后未及时返回 key %v %s", add, d)
		}
		info = udpInitial(t, srv, info)
		got["first"] = info
		data := udpNoFrame(t, srv, info)
		udpCheckURL(t, data, p.raw)
		if scene == "delete" {
			got["duplicate"] = shellAPI(t, srv, "addStreamProxy", args...)
		}
		switch scene {
		case "silent", "retry":
			got["wait"] = waitUDPSilence(t, srv, begin, scene, p.raw)
		case "delayed", "live":
			verifyUDPPlayback(t, srv, p, begin, scene)
		}
		if scene != "silent" && scene != "retry" {
			got["delete"] = shellAPI(t, srv, "delStreamProxy", "key", udpProxyKey)
		}
	}
	if scene == "delete" {
		got["readd"] = shellAPI(t, srv, "addStreamProxy", args...)
		udpNoFrame(t, srv, udpInitial(t, srv, shellAPI(t, srv, "getProxyInfo", "key", udpProxyKey)))
		got["list"] = udpList(t, srv, p.raw)
		got["redelete"] = shellAPI(t, srv, "delStreamProxy", "key", udpProxyKey)
	}
	trace := p.released(t, srv)
	if scene == "delayed" || scene == "live" {
		trace = udpPlaybackTrace(t, srv, trace)
	}
	got["trace"] = trace
	after := shellAPI(t, srv, "getProxyInfo", "key", udpProxyKey)
	if after["code"] != float64(-500) {
		t.Fatalf("注销后仍有同名代理 %v", after)
	}
	got["after"] = after
	got["removeAgain"] = shellAPI(t, srv, "delStreamProxy", "key", udpProxyKey)
	shellWaitFor(t, "UDP 代理注销", func() bool {
		return !cameraOnline(t, srv, udpProxyName, "rtsp") && !cameraOnline(t, srv, udpProxyName, "rtmp")
	})
	return got
}

// udpInitial 官方 PlayerProxy 先回复添加，再把状态文字从 connecting 写成 playing。
// 在这个窗口内逐次检查除状态文字外所有字段一致，必须在握手预算内进入 playing。Go 首查直接断言 playing。
func udpInitial(t *testing.T, srv harness.Server, info map[string]any) map[string]any {
	t.Helper()
	data, _ := info["data"].(map[string]any)
	if srv.Target() != harness.TargetOracle || data["status_str"] != "connecting" {
		return info
	}
	begin := time.Now()
	var next map[string]any
	shellWaitFor(t, "官方播放回调写入状态", func() bool {
		next = shellAPI(t, srv, "getProxyInfo", "key", udpProxyKey)
		d, _ := next["data"].(map[string]any)
		data["status_str"] = d["status_str"]
		if time.Since(begin) >= udpHandshakeLimit || data["status"] != float64(0) || !reflect.DeepEqual(info, next) {
			t.Fatalf("官方添加回调后状态不符 %v", next)
		}
		return d["status_str"] != "connecting"
	})
	t.Logf("官方首查 connecting，%v 后 %v", time.Since(begin), next)
	return next
}

// udpCheckURL 本机端口和容器地址每次分配，先完整核对请求原值再统一记录。
func udpCheckURL(t *testing.T, data map[string]any, raw string) {
	t.Helper()
	if data["url"] != raw {
		t.Fatalf("代理 URL 不符 %v", data)
	}
	data["url"] = "rtsp://<本机动态地址>/live/none"
}

// udpList 删后重加应当只有一个代理，检查列表与单项查询使用同一套协商状态。
func udpList(t *testing.T, srv harness.Server, raw string) map[string]any {
	t.Helper()
	list := shellAPI(t, srv, "listStreamProxy", "key", udpProxyKey)
	items, _ := list["data"].([]any)
	if len(items) != 1 {
		t.Fatal(list)
	}
	data, _ := items[0].(map[string]any)
	udpCheckURL(t, data, raw)
	return list
}

// udpNoFrame 未收到 RTP 时只允许查询到 SDP 提供的轨道，不能发布空流。
func udpNoFrame(t *testing.T, srv harness.Server, info map[string]any) map[string]any {
	t.Helper()
	data, _ := info["data"].(map[string]any)
	tracks, _ := data["tracks"].([]any)
	if info["code"] != float64(0) || data["status_str"] != "playing" || len(tracks) != 1 {
		t.Fatal(info)
	}
	tr, _ := tracks[0].(map[string]any)
	if tr["frames"] != float64(0) || cameraOnline(t, srv, udpProxyName, "rtsp") || cameraOnline(t, srv, udpProxyName, "rtmp") {
		t.Fatalf("无数据时提前发布 %v", info)
	}
	return data
}

// waitUDPSilence 轮询无包断流前后的状态，不靠固定等待猜测服务何时回收。
func waitUDPSilence(t *testing.T, srv harness.Server, begin time.Time, scene, raw string) any {
	t.Helper()
	var last float64
	var retryState map[string]any
	shellWaitFor(t, "无包断流", func() bool {
		info := shellAPI(t, srv, "getProxyInfo", "key", udpProxyKey)
		data, _ := info["data"].(map[string]any)
		if data["status_str"] != "playing" {
			t.Logf("无包 %v 后 %v", time.Since(begin), info)
			if scene == "retry" {
				udpCheckURL(t, data, raw)
				retryState = info
			}
			return true
		}
		last = udpNoFrame(t, srv, info)["liveSecs"].(float64)
		return false
	})
	elapsed := time.Since(begin)
	period := udpTimeoutWindow(t, srv, elapsed, last)
	if scene == "retry" {
		// liveSecs 是本次自动回收的实际时间，先与服务的检查时刻逐秒核对再从金样中移除。
		data := retryState["data"].(map[string]any)
		if data["liveSecs"] != float64(period/time.Second) {
			t.Fatalf("断流计时 %v", data)
		}
		delete(data, "liveSecs")
		shellWaitFor(t, "重试失败后退出", func() bool { return shellAPI(t, srv, "getProxyInfo", "key", udpProxyKey)["code"] == float64(-500) })
		d := time.Since(begin)
		t.Logf("重试后回收 %v", d)
		if d-elapsed < udpRetryMin || d-elapsed > udpRetryMax {
			t.Fatal("重试间隔不符")
		}
	}
	return retryState
}

// udpTimeoutWindow 官方 RtspPlayer 以大于五秒判定断流，第二次检查恰好五秒时延到第三次。
// 实测两个窗口分别在 5.05 和 7.59 秒，不能把七秒握手定时器触发误当成正常回收。
func udpTimeoutWindow(t *testing.T, srv harness.Server, d time.Duration, last float64) time.Duration {
	t.Helper()
	if d >= udpSilentMin && d <= udpSilentMax && last >= 4 {
		return 2 * udpCheckPeriod
	}
	if srv.Target() == harness.TargetOracle && d >= udpSilentMin+udpCheckPeriod && d <= udpSilentMax+udpCheckPeriod && last >= 7 {
		return 3 * udpCheckPeriod
	}
	t.Fatalf("无包时长 %v，最后一次 liveSecs=%v", d, last)
	return 0
}

// 允许超长：发送协程、拉流和退出同用一个上下文，确保失败时也有确定的回收顺序。
// verifyUDPPlayback 等过指定的无包窗口才发送真实视频，使用代理地址解码以验证媒体已经发布。
func verifyUDPPlayback(t *testing.T, srv harness.Server, p *udpPeer, begin time.Time, scene string) {
	t.Helper()
	if scene == "delayed" {
		shellWaitFor(t, "延迟首包", func() bool {
			udpNoFrame(t, srv, shellAPI(t, srv, "getProxyInfo", "key", udpProxyKey))
			return time.Since(begin) >= udpFirstDelay
		})
	}
	t.Logf("开始发送 RTP %v", time.Since(begin))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- p.send(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	shellWaitFor(t, "代理上线", func() bool {
		return cameraOnline(t, srv, udpProxyName, "rtmp") && cameraOnline(t, srv, udpProxyName, "rtsp")
	})
	decodeUDPVideo(t, srv, ctx)
	shellWaitFor(t, "跨过握手时限后仍在收包", func() bool {
		info := shellAPI(t, srv, "getProxyInfo", "key", udpProxyKey)
		data, _ := info["data"].(map[string]any)
		tracks, _ := data["tracks"].([]any)
		if data["status_str"] != "playing" || len(tracks) != 1 {
			t.Fatal(info)
		}
		if time.Since(begin) < udpLiveWindow {
			return false
		}
		t.Logf("收包至 %v %v", time.Since(begin), info)
		tr, _ := tracks[0].(map[string]any)
		frames, _ := tr["frames"].(float64)
		live, _ := data["liveSecs"].(float64)
		if live < 7 || frames < udpMinFrames || tr["codec_id_name"] != "H264" {
			t.Fatal("播放时长或实收帧数不符")
		}
		return true
	})
}

// decodeUDPVideo 从代理名解码多张画面，排除只有 SDP 和配置包的假成功。
func decodeUDPVideo(t *testing.T, srv harness.Server, ctx context.Context) {
	t.Helper()
	url := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/" + udpProxyName
	probe, stop := context.WithTimeout(ctx, shellAPITimeout)
	defer stop()
	out, err := exec.CommandContext(probe, "ffprobe", "-v", "error", "-analyzeduration", "500000", "-read_intervals", "%+1", "-select_streams", "v", "-show_entries", "frame=pict_type,width,height", "-of", "csv=p=0", url).CombinedOutput()
	t.Logf("解码 %s", out)
	if err != nil || strings.Count(string(out), "96,64,I") < udpDecodeFrames {
		t.Fatalf("视频解码失败 %v", err)
	}
}
