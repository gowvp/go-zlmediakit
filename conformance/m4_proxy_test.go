package conformance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// m4Stream 把代理和摄像头分开命名，避免播放器绕过代理直接读取源流。
const m4Stream = "m4relay"

// TestM4ProxyPlayback 先测单机闭环，再让被测服务从独立官方容器拉流，防止本机回环掩盖跨进程问题。
func TestM4ProxyPlayback(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, source := range []string{"local", "oracle"} {
		t.Run(source, func(t *testing.T) {
			srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
				hlsOverlay("protocol", "enable_hls", "0"), hlsOverlay("protocol", "enable_hls_fmp4", "1"),
				hlsOverlay("protocol", "enable_ts", "0"), hlsOverlay("protocol", "enable_fmp4", "0"),
			}})
			camera := srv
			host := "127.0.0.1"
			if source == "oracle" {
				t.Setenv("ZLM_TARGET", "oracle")
				camera = harness.StartServer(t, harness.StartOptions{})
				if srv.Target() == harness.TargetOracle {
					host = "host.docker.internal"
				}
			}
			cameraPush(t, camera, "m4camera", false)
			raw := fmt.Sprintf("rtsp://%s:%d/live/m4camera", host, camera.Ports().RTSP)
			// 只重复两轮，第二轮必须能用原名拉到仍在发布的摄像头。
			for range 2 {
				m4ProxyRound(t, srv, raw)
				if !cameraOnline(t, camera, "m4camera", "rtsp") {
					t.Fatal("关闭代理误伤摄像头")
				}
			}
		})
	}
}

// m4ProxyRound 按 TestOwl_ClientMedia 的请求顺序检查实际来源、三种播放出口和强制关闭后的回收。
func m4ProxyRound(t *testing.T, srv harness.Server, raw string) {
	t.Helper()
	proxy := map[string]any{
		"app": "live", "stream": m4Stream, "vhost": pusherVhost, "url": raw,
		"retry_count": 3, "rtp_type": 0, "timeout_sec": 10, "enable_hls_fmp4": true, "enable_audio": true,
		"enable_rtsp": true, "enable_rtmp": true, "add_mute_audio": true, "auto_close": true,
	}
	key := pusherVhost + "/live/" + m4Stream
	add := m4Post(t, srv, "addStreamProxy", proxy)
	data, ok := add["data"].(map[string]any)
	if !ok || data["key"] != key {
		t.Fatalf("代理键不符 %v", add)
	}
	query := map[string]any{"vhost": pusherVhost, "schema": "rtsp", "app": "live", "stream": m4Stream}
	shellWaitFor(t, "RTSP 代理双轨上线", func() bool {
		list, ok := m4Post(t, srv, "getMediaList", query)["data"].([]any)
		if !ok || len(list) != 1 {
			return false
		}
		item, ok := list[0].(map[string]any)
		if !ok || item["stream"] != m4Stream || item["schema"] != "rtsp" || item["originUrl"] != raw {
			t.Fatalf("摄像头来源不符 %v", item)
		}
		tracks, ok := item["tracks"].([]any)
		return ok && len(tracks) == 2
	})
	m4Decode(t, srv)
	// HLS-fMP4 要等首片写出才登记，一秒的播放窗口可能早于首片完成。
	t.Logf("播放结束时 HLS-fMP4 是否已登记 %t", cameraOnline(t, srv, m4Stream, "hls.fmp4"))
	waitRecordSource(t, srv, m4Stream, "hls.fmp4", true)
	m4Close(t, srv, key)
}

// m4Decode 三路并发拉同一条代理，逐路检查一秒内的双轨有效帧、分辨率和采样率。
func m4Decode(t *testing.T, srv harness.Server) {
	t.Helper()
	var readers sync.WaitGroup
	for _, raw := range []string{
		"rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/" + m4Stream,
		"rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/" + m4Stream,
		srv.HTTPBaseURL() + "/live/" + m4Stream + ".live.flv",
	} {
		readers.Go(func() { cameraDecode(t, raw) })
	}
	readers.Wait()
}

// m4Close 等待所有协议和代理任务同步注销，再重复关闭，防止接口先返回成功却仍能查到流。
func m4Close(t *testing.T, srv harness.Server, key string) {
	t.Helper()
	args := map[string]any{"app": "live", "stream": m4Stream, "force": true}
	closed := m4Post(t, srv, "close_streams", args)
	t.Logf("关闭代理 %v", closed)
	if closed["count_hit"] != float64(3) || closed["count_closed"] != float64(3) {
		t.Fatalf("没有关闭 RTSP、RTMP 和 HLS-fMP4 三个登记项 %v", closed)
	}
	shellWaitFor(t, "代理和媒体全部注销", func() bool {
		list := m4Post(t, srv, "getMediaList", map[string]any{"app": "live", "stream": m4Stream})
		return list["data"] == nil && m4ProxyGone(t, srv, key)
	})
	again := m4Post(t, srv, "close_streams", args)
	if again["count_hit"] != float64(0) || again["count_closed"] != float64(0) {
		t.Fatalf("重复关闭仍命中 %v", again)
	}
}

// m4ProxyGone 单独查询代理是否已删除。服务端返回 -500 后会异步断开连接，
// 即使响应头仍写着 keep-alive，也不能让后续的关流请求复用这次查询的连接。
func m4ProxyGone(t *testing.T, srv harness.Server, key string) bool {
	t.Helper()
	q := url.Values{"secret": {srv.Secret()}, "key": {key}}
	client := http.Client{Timeout: shellAPITimeout, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	resp, err := client.Get(srv.HTTPBaseURL() + "/index/api/getProxyInfo?" + q.Encode())
	if err != nil {
		t.Fatalf("getProxyInfo 请求失败，错误类型 %T", err)
	}
	defer func() {
		_ = resp.Body.Close() // 尽力清理：回收本次查询的响应体
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("getProxyInfo 异常，HTTP %d，解析错误 %v", resp.StatusCode, err)
	}
	return out["code"] == float64(-500)
}

// m4Post 复用客户端 JSON 构造，逐次检查状态和业务码，避免把失败的列表查询当成已注销。
func m4Post(t *testing.T, srv harness.Server, name string, args map[string]any) map[string]any {
	t.Helper()
	args["secret"] = srv.Secret()
	req := owlPost(t, name, args)
	client := http.Client{Timeout: shellAPITimeout}
	resp, err := client.Post(srv.HTTPBaseURL()+req.Target, "application/json", bytes.NewReader(req.Body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = resp.Body.Close() // 尽力清理：释放本次请求的回环连接
	}()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK || out["code"] != float64(0) {
		t.Fatalf("%s 失败，HTTP %d，响应 %v，解析错误 %v", name, resp.StatusCode, out, err)
	}
	return out
}
