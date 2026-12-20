package conformance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/stat"
)

const (
	// statisticPath 单独接收保活，避免把其他回调当成采样点。
	statisticPath = "/index/hook/on_server_keepalive"
	// statisticWait 给官方版的异步回收和下一次保活留出时间。
	statisticWait = 6 * time.Second
)

type statisticProbe struct {
	started bool
	srv     harness.Server
	hooks   *harness.HookServer
	base    map[string]uint64
}

// TestStatisticLifecycle 从同机 RTSP 代理播放 HTTP-FLV，同时保留原始 RTMP 发布和代理拉流连接。
func TestStatisticLifecycle(t *testing.T) {
	harness.RequireFFmpeg(t)
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target.External() {
		t.Skip("需要独占进程设置保活地址并检查空载基线")
	}
	h := harness.StartHookServer(t)
	h.SetHandler(statisticPath, harness.HookHandler{Headers: []harness.Header{hdr("Connection", "close")}, Body: []byte(`{"code":0}`)})
	srv := harness.StartServer(t, harness.StartOptions{Hook: h, HookNames: []string{"on_server_keepalive"}, ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("hook", "alive_interval", "0.5"), hlsOverlay("protocol", "continue_push_ms", "0"),
		hlsOverlay("protocol", "enable_hls", "0"), hlsOverlay("protocol", "enable_fmp4", "0"), hlsOverlay("protocol", "enable_ts", "0"),
	}})
	p := statisticProbe{srv: srv, hooks: h}
	p.base = p.read(t)
	if p.base[stat.TcpSession] != 1 || p.base[stat.TcpClient] != 0 || p.base[stat.UdpSession] != 0 || p.base[stat.Socket] == 0 {
		t.Fatal("空载时只允许查询本身占用一条连接", p.base)
	}
	p.check(t, 0, 0, 0)
	p.started = true
	_, camera := proxyCamera(t, srv, "rtmp")
	p.check(t, 1, 1, 0)
	p.relay(t)
	p.check(t, 1, 1, 0)
	if err := camera.Stop(); err != nil {
		t.Fatal(err)
	}
	p.check(t, 0, 0, 0)
	_, camera = proxyCamera(t, srv, "rtmp")
	p.check(t, 1, 1, 0)
	if err := camera.Stop(); err != nil {
		t.Fatal(err)
	}
	p.check(t, 0, 0, 0)
	if err := srv.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// relay 以实际读到的双轨为准，采样时不关闭播放器，以便核对三条入站连接和一条出站连接。
func (p statisticProbe) relay(t *testing.T) {
	t.Helper()
	raw := "rtsp://" + harness.ServerAddr(p.srv, p.srv.Ports().RTSP) + "/live/camerartmp"
	add := shellAPI(t, p.srv, "addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", "relay", "url", raw, "enable_hls", "0", "rtp_type", "0")
	if add["code"] != float64(0) {
		t.Fatal(add)
	}
	client := http.Client{Timeout: flvWait}
	resp, err := client.Get(p.srv.HTTPBaseURL() + "/live/relay.live.flv")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() // 尽力清理：验证失败时关闭读者
	b, err := flvClip(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	tracks, err := flvProbe(t, b)
	if err != nil || len(tracks) != 2 {
		t.Fatal(tracks, err)
	}
	t.Logf("代理样本含至少 %d 帧视频和 AAC 音频，双轨解码成功，轨道 %+v", flvVideoFrames, tracks)
	for _, tr := range tracks {
		if tr.CodecType == "video" && (tr.CodecName != "h264" || tr.Width != 320 || tr.Height != 240) || tr.CodecType == "audio" && (tr.CodecName != "aac" || tr.SampleRate != 44100) {
			t.Fatal(tr)
		}
	}
	p.check(t, 2, 3, 1)
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if del := shellAPI(t, p.srv, "delStreamProxy", "key", "__defaultVhost__/live/relay"); del["code"] != float64(0) {
		t.Fatal(del)
	}
}

// read 对接口和保活共用的数字类型做严格校验，避免零值掩盖缺键。
func (p statisticProbe) read(t *testing.T) map[string]uint64 {
	t.Helper()
	m := shellAPI(t, p.srv, "getStatistic")
	if m["code"] != float64(0) {
		t.Fatal(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return statisticData(t, b)
}

// statisticData 只允许官方的十六个无符号计数，动态值另按阶段检查。
func statisticData(t *testing.T, b []byte) map[string]uint64 {
	t.Helper()
	var m struct{ Data map[string]uint64 }
	if err := json.Unmarshal(b, &m); err != nil || len(m.Data) != 16 {
		t.Fatalf("统计响应 %s: %v", b, err)
	}
	for _, key := range stat.NewRegistry().Names() {
		if _, ok := m.Data[key]; !ok {
			t.Fatal("缺少", key)
		}
	}
	return m.Data
}

// check 用同一组存活对象核对接口和随后收到的保活；采样时刻不同，允许回收稍后完成。
func (p statisticProbe) check(t *testing.T, streams, sessions, clients uint64) {
	t.Helper()
	deadline := time.Now().Add(statisticWait)
	want := fmt.Sprintf("推流 %d 入站 %d 出站 %d", streams, sessions, clients)
	var api, hook map[string]uint64
	for time.Now().Before(deadline) {
		api = p.read(t)
		n := len(p.hooks.Records()) + 1
		calls, err := p.hooks.WaitFor(statisticPath, n, statisticWait)
		if err != nil {
			t.Fatal(err)
		}
		hook = statisticData(t, calls[n-1].Body)
		t.Logf("%s API %v 保活 %v", want, api, hook)
		if p.matches(api, streams, sessions, clients) && p.matches(hook, streams, sessions, clients) {
			entries, _ := shellAPI(t, p.srv, "getMediaList")["data"].([]any)
			if uint64(len(entries)) != 2*streams {
				t.Fatalf("登记源数量为 %d，预期 %d", len(entries), 2*streams)
			}
			return
		}
	}
	t.Fatalf("%s 未达到，基线 %v，API %v，保活 %v", want, p.base, api, hook)
}

// matches 只开启 RTMP 和 RTSP 两种媒体输出。官方版按线程复制监听，连接数按空载增量比较。
func (p statisticProbe) matches(d map[string]uint64, streams, sessions, clients uint64) bool {
	sources := 2 * streams
	// 固定官方版还统计未登记的内部对象。首次推流后，单路为 4、两路为 7，全部关闭仍有 1 个。
	if p.srv.Target() == harness.TargetOracle && p.started {
		sources = 1 + 3*streams
	}
	return d[stat.MediaSource] == sources && d[stat.UdpSession] == 0 && d[stat.MultiMediaSourceMuxer] == streams &&
		d[stat.TcpServer] > 0 && d[stat.UdpServer] > 0 && d[stat.TcpServer] == p.base[stat.TcpServer] && d[stat.UdpServer] == p.base[stat.UdpServer] &&
		d[stat.TcpSession] == p.base[stat.TcpSession]+sessions && d[stat.TcpClient] == p.base[stat.TcpClient]+clients && d[stat.Socket] == p.base[stat.Socket]+sessions+clients
}
