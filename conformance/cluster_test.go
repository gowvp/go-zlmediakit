package conformance

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// originHost 让容器和宿主进程访问同一台本机源站，端口由测试台分配。
func originHost(t *testing.T, port int) string {
	t.Helper()
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	host := "127.0.0.1"
	if target == harness.TargetOracle {
		host = "host.docker.internal"
	}
	return fmt.Sprintf("%s:%d", host, port)
}

// TestClusterRotate 用两个总是返回 404 的源站记录实际轮转顺序和原始查询串。
func TestClusterRotate(t *testing.T) {
	hs := harness.StartHookServer(t)
	base := "http://" + originHost(t, hs.Port())
	origin := base + "/o1/%s/%s/hls.m3u8;" + base + "/o2/%s/%s/hls.m3u8"
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "触发三次缺流并检查源站请求", Start: harness.StartOptions{
		Hook: hs, HookNames: []string{"on_play", "on_stream_not_found", "on_stream_none_reader"},
		ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("cluster", "origin_url", origin), hlsOverlay("cluster", "timeout_sec", "2.5"), hlsOverlay("cluster", "retry_count", "0"), hlsOverlay("general", "maxStreamWaitMS", "6000")},
	}})
	for _, stream := range []string{"clua", "club", "cluc"} {
		for _, name := range []string{"o1", "o2"} {
			hs.SetHandler("/"+name+"/rtp/"+stream+"/hls.m3u8", harness.HookHandler{StatusCode: 404, Body: []byte("nope")})
		}
		start := time.Now()
		resp := hlsGet(c, "/rtp/"+stream+"/hls.m3u8?token="+stream)
		if resp.Status != 404 || time.Since(start) >= 5*time.Second {
			t.Fatalf("回源失败没有及时返回 404，状态 %d，耗时 %v", resp.Status, time.Since(start))
		}
	}
	c.Doc("源站请求和缺流回调", func(harness.Server) (any, error) {
		var items []string
		for _, r := range hs.Records() {
			if !strings.Contains(r.Target, "/on_play") {
				items = append(items, r.Method+" "+r.Target)
			}
		}
		if len(items) == 0 {
			return nil, fmt.Errorf("源站未收到请求")
		}
		t.Logf("源站请求 %v", items)
		return items, nil
	})
}

// TestClusterOriginPlay 用独立源站推双轨，检查边缘节点只在播放时拉取，并能解码关键帧。
func TestClusterOriginPlay(t *testing.T) {
	harness.RequireFFmpeg(t)
	source := harness.StartServer(t, harness.StartOptions{})
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "热更新回源地址并播放独立源站的音视频"})
	for _, scheme := range []string{"rtsp", "rtmp"} {
		c.Doc(scheme+" 回源解码", func(edge harness.Server) (any, error) {
			proxyCamera(t, source, scheme)
			port := source.Ports().RTMP
			if scheme == "rtsp" {
				port = source.Ports().RTSP
			}
			origin := scheme + "://" + originHost(t, port) + "/%s/%s"
			set := shellAPI(t, edge, "setServerConfig", "cluster.origin_url", origin, "cluster.timeout_sec", "3.5", "cluster.retry_count", "0")
			if set["code"] != float64(0) {
				return nil, fmt.Errorf("更新配置失败 %v", set)
			}
			stream := "camera" + scheme
			if streamOnline(edge, stream) {
				return nil, fmt.Errorf("播放前已出现代理")
			}
			proxyDecode(t, edge, stream)
			info := shellAPI(t, edge, "getMediaInfo", "schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", stream)
			tracks, _ := info["tracks"].([]any)
			if len(tracks) != 2 {
				return nil, fmt.Errorf("回源双轨不完整 %v", info)
			}
			t.Logf("%s 已解码 320x240 I 帧，轨道 %d", scheme, len(tracks))
			return map[string]any{"tracks": len(tracks), "origin": info["originTypeStr"], "set": set}, nil
		})
	}
}

// TestClusterConfigRead 只提取这两个章节，避免随机端口和其他模块的默认值影响断言。
func TestClusterConfigRead(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "更新并回读集群与组播配置"})
	args := []string{"cluster.origin_url", "rtsp://127.0.0.1/%s/%s", "cluster.timeout_sec", "1.25", "cluster.retry_count", "2", "multicast.addrMin", "239.23.7.1", "multicast.addrMax", "239.23.7.2", "multicast.udpTTL", "0"}
	for _, step := range []string{"默认值", "更新", "重复设置"} {
		c.Doc(step, func(s harness.Server) (any, error) {
			result := map[string]any{}
			if step != "默认值" {
				result["set"] = shellAPI(t, s, "setServerConfig", args...)
			}
			data, _ := shellAPI(t, s, "getServerConfig")["data"].([]any)
			if len(data) != 1 {
				return nil, fmt.Errorf("配置响应异常")
			}
			values, _ := data[0].(map[string]any)
			for i := 0; i < len(args); i += 2 {
				key := args[i]
				if values[key] == nil || step != "默认值" && values[key] != args[i+1] {
					return nil, fmt.Errorf("%s 回读值异常 %v", key, values[key])
				}
				result[key] = values[key]
			}
			return result, nil
		})
	}
}
