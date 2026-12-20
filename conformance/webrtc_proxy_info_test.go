package conformance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// 代理名与摄像头名分开，避免误查源流。
	iceProxyKey = "__defaultVhost__/live/iceinfo"
	iceProxyAPI = "getWebrtcProxyPlayerInfo"
	// 等待播放鉴权时观察首次连接，避免用固定休眠猜测进度。
	iceHookDelay = time.Second
)

// proxyInfoRequest 保留候选对的 64 位优先级，出错时不输出含密钥的请求地址。
func proxyInfoRequest(srv harness.Server, name string, q url.Values) (map[string]any, error) {
	client := http.Client{Timeout: shellPollTimeout, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.PostForm(srv.HTTPBaseURL()+"/index/api/"+name, q)
	if err != nil {
		return nil, fmt.Errorf("%s 请求失败，错误类型 %T", name, err)
	}
	defer resp.Body.Close() // 尽力清理：每个响应只读一次
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	var result map[string]any
	if err := dec.Decode(&result); err != nil {
		return nil, err
	}
	return result, nil
}

// TestProxyInfoErrors 验证鉴权先于参数校验，鉴权失败不得返回传输数据。
func TestProxyInfoErrors(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{})
	for _, tc := range []struct {
		name      string
		q         url.Values
		code, msg string
	}{
		{"missingSecret", url.Values{}, "-100", "Please login first"},
		{"wrongSecret", url.Values{"secret": {"bad"}, "key": {iceProxyKey}}, "-100", "Please login first"},
		{"missingKey", url.Values{"secret": {srv.Secret()}}, "-300", `Required parameter missed: "key"`},
		{"unknownKey", url.Values{"secret": {srv.Secret()}, "key": {iceProxyKey}}, "-500", "Stream proxy not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := proxyInfoRequest(srv, iceProxyAPI, tc.q)
			if err != nil || out["code"] != json.Number(tc.code) || out["msg"] != tc.msg || out["data"] != nil {
				t.Fatalf("code=%v msg=%v err=%v", out["code"], out["msg"], err)
			}
		})
	}
}

// TestProxyICEInfo 让同一 WHEP 应答带两个地址的 UDP 和 TCP 候选，验证真实连接的每张列表。
func TestProxyICEInfo(t *testing.T) {
	harness.RequireFFmpeg(t)
	hook := harness.StartHookServer(t)
	srv := harness.StartServer(t, harness.StartOptions{Hook: hook, HookNames: []string{"on_play"}, ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("general", "wait_add_track_ms", "0"),
	}})
	proxyCamera(t, srv, "rtmp")
	src := shellAPI(t, srv, "getMediaInfo", "schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", "camerartmp")
	ip := src["originSock"].(map[string]any)["local_ip"].(string)
	// 官方跳过回环网卡，用源流实际接入的本地 IP 让容器回包与候选一致。
	var lastID string
	for i, other := range []string{"127.0.0.2", "127.0.0.3"} {
		shellSetConfig(t, srv, map[string]string{"rtc.externIP": ip + "," + other})
		pending := startICEProxy(t, srv, hook)
		id, ok := pending["transport_id"].(string)
		if !ok || id == "" || id == lastID {
			t.Fatalf("第 %d 次连接没有分配独立 ID", i+1)
		}
		lastID = id
		for range 2 {
			data := queryICEProxy(t, srv, true)
			if data["transport_id"] != id {
				t.Fatal("同一连接的 ID 发生变化")
			}
			checkProxyICE(t, srv, data["ice_checklists"].(map[string]any), ip, other)
		}
		verifyICEProxyMedia(t, srv, i)
	}
}

// verifyICEProxyMedia 验证代理名下的实际解码、鉴权和删除。原流与代理使用不同名称。
func verifyICEProxyMedia(t *testing.T, srv harness.Server, round int) {
	t.Helper()
	shellWaitFor(t, "代理源注册", func() bool { return streamOnline(srv, "iceinfo") })
	if denied := shellAPI(t, srv, iceProxyAPI, "key", iceProxyKey, "secret", "bad"); denied["code"] != float64(-100) || denied["msg"] != "Please login first" || denied["data"] != nil {
		t.Fatal("活跃会话错误鉴权未正确拒绝")
	}
	// 官方自拉删除后仍可查到旧媒体源，第二次解码无法证明取到了新连接。
	// 两端都核对新的传输 ID 和候选，Go 版还要确认每次都能独立解码并注销。
	if round == 0 || srv.Target() == harness.TargetGo {
		proxyDecode(t, srv, "iceinfo")
		t.Log("代理流解码窗口 1 秒，已收到 320×240 I 帧")
	}
	if del := shellAPI(t, srv, "delStreamProxy", "key", iceProxyKey); del["code"] != float64(0) || del["data"].(map[string]any)["flag"] != true {
		t.Fatal(del)
	}
	if out := shellAPI(t, srv, iceProxyAPI, "key", iceProxyKey); out["code"] != float64(-500) || out["msg"] != "Stream proxy not found" || out["data"] != nil {
		t.Fatal("删除后仍能查到旧连接")
	}
	if srv.Target() == harness.TargetGo {
		shellWaitFor(t, "代理源注销", func() bool { return !streamOnline(srv, "iceinfo") })
	}
}

// 允许超长：同一个 Hook 事件把异步建连、查询和接收应答串起来，便于核对顺序。
// startICEProxy 通过播放 Hook 确认请求已到达 WHEP，再并发查询尚未返回应答的连接。
func startICEProxy(t *testing.T, srv harness.Server, hook *harness.HookServer) map[string]any {
	t.Helper()
	q := url.Values{"secret": {srv.Secret()}, "vhost": {"__defaultVhost__"}, "app": {"live"}, "stream": {"iceinfo"}, "url": {fmt.Sprintf("webrtc://127.0.0.1:%d/live/camerartmp", srv.Ports().HTTP)}, "retry_count": {"0"}, "enable_hls": {"0"}}
	// 解码同样会触发播放 Hook，只等待这次调用之后的下一条请求。
	n := 1
	for _, call := range hook.Records() {
		if call.Path() == hlsPlayHook {
			n++
		}
	}
	hook.SetHandler(hlsPlayHook, harness.HookHandler{Body: []byte(`{"code":0}`), Delay: iceHookDelay})
	done := make(chan error, 1)
	go func() {
		out, err := proxyInfoRequest(srv, "addStreamProxy", q)
		if err == nil && out["code"] != json.Number("0") {
			err = fmt.Errorf("建连失败，code=%v msg=%v", out["code"], out["msg"])
		}
		done <- err
	}()
	if _, err := hook.WaitFor(hlsPlayHook, n, shellAPITimeout); err != nil {
		t.Fatal(err)
	}

	before := queryICEProxy(t, srv, false)
	hook.SetHandler(hlsPlayHook, harness.HookHandler{Body: []byte(`{"code":0}`)})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	ice := before["ice_checklists"].(map[string]any)
	if pair, ok := ice["selected_pair"]; !ok || pair != nil || ice["ice_state"] != "Running" {
		t.Fatal(ice)
	}
	for _, key := range []string{"local_candidates", "remote_candidates", "checklists"} {
		if len(proxyICEList(t, ice, key)) != 0 {
			t.Fatal("尚未收到应答时不应返回检查项或旧候选")
		}
	}
	return before
}

// queryICEProxy 同时核对传输阶段与协议名。官方在已创建 DTLS 对象时即报告 connected。
func queryICEProxy(t *testing.T, srv harness.Server, ready bool) map[string]any {
	t.Helper()
	lookup := url.Values{"secret": {srv.Secret()}, "key": {iceProxyKey}}
	out, err := proxyInfoRequest(srv, iceProxyAPI, lookup)
	data, ok := out["data"].(map[string]any)
	if err != nil || !ok || out["code"] != json.Number("0") || out["msg"] != "success" {
		t.Fatalf("查询失败，code=%v msg=%v err=%v", out["code"], out["msg"], err)
	}
	for name, want := range map[string]any{"stream_key": iceProxyKey, "role": "client", "signaling_protocol": "whep_whip", "has_offer_sdp": true, "has_answer_sdp": ready, "srtp_send_ready": ready, "srtp_recv_ready": ready, "dtls_state": "connected"} {
		if data[name] != want {
			t.Fatalf("%s=%v，期望 %v", name, data[name], want)
		}
	}
	return data
}

// proxyICEList 对空数组也检查类型和计数，避免缺字段或 null 被误判为空列表。
func proxyICEList(t *testing.T, ice map[string]any, name string) []any {
	t.Helper()
	list, ok := ice[name].([]any)
	if !ok || ice[name+"_count"] != json.Number(strconv.Itoa(len(list))) {
		t.Fatalf("%s 列表和计数不符 %v", name, ice)
	}
	return list
}

// checkProxyICE 逐项匹配应答中两组 UDP/TCP 候选。地址可复用，只有协议对应的优先级能区分两项。
// 允许超长：在同一次响应里交叉检查选中项、候选、检查列表，不能混用不同查询时刻的数据。
func checkProxyICE(t *testing.T, srv harness.Server, ice map[string]any, ip, other string) {
	t.Helper()
	udp, tcp := srv.Ports().RTCUDP, srv.Ports().RTCTCP
	want := map[json.Number]string{"120": fmt.Sprintf("%s:%d", ip, udp), "115": fmt.Sprintf("%s:%d", ip, tcp), "110": fmt.Sprintf("%s:%d", other, udp), "105": fmt.Sprintf("%s:%d", other, tcp)}
	remote := proxyICEList(t, ice, "remote_candidates")
	for _, v := range remote {
		c := v.(map[string]any)
		priority := c["priority"].(json.Number)
		if c["type"] != "host" || want[priority] != fmt.Sprint(c["host"], ":", c["port"]) || c["base_host"] != c["host"] || c["base_port"] != c["port"] {
			t.Fatal("远端候选不符", c)
		}
		delete(want, priority)
	}
	if len(want) != 0 {
		t.Fatal("缺少候选", want)
	}
	selected, ok := ice["selected_pair"].(map[string]any)
	if !ok || ice["ice_state"] != "Completed" || !slices.Contains([]string{fmt.Sprintf("%s:%d", ip, udp), fmt.Sprintf("%s:%d", ip, tcp)}, selected["remote_addr"].(string)) {
		t.Fatal("实际选择与服务监听不符", ice)
	}
	local := proxyICEList(t, ice, "local_candidates")
	checks := proxyICEList(t, ice, "checklists")
	if len(local) == 0 || len(checks) < 2 {
		t.Fatal("只返回选中链路", ice)
	}
	found := false
	for _, v := range checks {
		c := v.(map[string]any)
		left, right, ok := strings.Cut(c["candidate_pair"].(string), " <-> ")
		if !ok || !slices.Contains([]string{"waiting", "frozen", "in_progress", "succeeded", "failed"}, c["state"].(string)) {
			t.Fatal(c)
		}
		l := icePriorities(local, left)
		r := icePriorities(remote, right)
		if !validICEPriority(l, r, c["priority"].(json.Number)) {
			t.Fatalf("检查项与候选或优先级不符 %v %v %v", c, l, r)
		}
		if selected["candidate_pair"] == c["candidate_pair"] && c["nominated"] == true && c["state"] == "succeeded" && strings.HasSuffix(left, " "+selected["local_addr"].(string)) && strings.HasSuffix(right, " "+selected["remote_addr"].(string)) {
			found = true
		}
	}
	if !found {
		t.Fatal("没有成功提名的选中项", ice)
	}
	t.Logf("ICE %v，本地 %d、远端 %d、检查 %d，实际链路 %s", ice["ice_state"], len(local), len(remote), len(checks), selected["candidate_pair"])
}

// icePriorities 按类型和地址找到候选，保留同一地址的两种传输，测试输入只有两个地址。
func icePriorities(list []any, name string) []uint64 {
	var priorities []uint64
	for _, v := range list {
		c := v.(map[string]any)
		if name == fmt.Sprint(c["type"], " ", c["host"], ":", c["port"]) {
			n, err := c["priority"].(json.Number).Int64()
			if err == nil && n > 0 {
				priorities = append(priorities, uint64(n))
			}
		}
	}
	return priorities
}

// validICEPriority 用官方公式复算优先级，每个地址至多两种传输，保留 64 位整数精度。
func validICEPriority(local, remote []uint64, got json.Number) bool {
	for _, l := range local {
		for _, r := range remote {
			n := min(l, r)<<32 | (2 * max(l, r))
			if l > r {
				n++
			}
			if strconv.FormatUint(n, 10) == got.String() {
				return true
			}
		}
	}
	return false
}
