package hook

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/jsonx"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// mediaEnv 是客户端和它对应的接收器。
type mediaEnv struct {
	c *Client
	r *receiver
}

// mediaHookEnv 创建一个开启全部媒体类回调、都指向同一个接收器的客户端。
func mediaHookEnv(t *testing.T, extra map[string]string, replies ...func(http.ResponseWriter)) mediaEnv {
	t.Helper()
	r := newReceiver(t, replies...)
	conf := map[string]string{"hook.enable": "1", "hook.retry": "0", "hook.timeoutSec": "1"}
	for _, k := range []string{"on_publish", "on_play", "on_flow_report", "on_stream_changed", "on_stream_none_reader", "on_stream_not_found"} {
		conf["hook."+k] = r.srv.URL + "/" + k
	}
	for k, v := range extra {
		conf[k] = v
	}
	return mediaEnv{c: New(newConfig(t, conf), nil), r: r}
}

// mediaClient 同 mediaHookEnv，但只返回客户端（用不到接收器时用）。
func mediaClient(t *testing.T, extra map[string]string, replies ...func(http.ResponseWriter)) *Client {
	t.Helper()
	return mediaHookEnv(t, extra, replies...).c
}

// testInfo 是测试用的播放地址信息。
func testInfo() media.MediaInfo {
	return media.MediaInfo{
		MediaTuple: media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "s1", Params: "token=abc"},
		Schema:     "rtmp",
	}
}

// testSession 是测试用的会话。
var testSession = Session{IP: "1.2.3.4", Port: 5678, ID: "7-9"}

// bodyKeys 返回请求体的键（已排序），方便和官方字段表比对。
func bodyKeys(b map[string]any) []string {
	keys := make([]string, 0, len(b))
	for k := range b {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// wantKeys 断言请求体的键集合正好等于 want（自动附加的 mediaServerId、hook_index 也算在内）。
func wantKeys(t *testing.T, name string, got map[string]any, want ...string) {
	t.Helper()
	want = append(want, "mediaServerId", "hook_index")
	slices.Sort(want)
	if g := bodyKeys(got); !slices.Equal(g, want) {
		t.Errorf("%s 的字段不对:\n got  %v\n want %v", name, g, want)
	}
}

// TestPublishBodyAndDefaults on_publish 的请求体字段和官方一致；响应里的字段覆盖转协议选项，没写的保持默认。
func TestPublishBodyAndDefaults(t *testing.T) {
	reply := textReply(200, `{"code":0,"enable_hls":true,"enable_mp4":1,"mp4_max_second":"30","continue_push_ms":1500,"stream_replace":"new/name","modify_stamp":null,"max_track":3.0,"app":{"x":1}}`)
	env := mediaHookEnv(t, nil, reply)
	c, r := env.c, env.r
	opt, err := c.Publish(context.Background(), testInfo(), media.OriginRTMPPush, testSession)
	if err != nil {
		t.Fatal(err)
	}
	got := r.at(0)
	wantKeys(t, "on_publish", got.body, "schema", "protocol", "vhost", "app", "stream", "params", "ip", "port", "id", "originType", "originTypeStr")
	if got.body["protocol"] != "rtmp" || got.body["ip"] != "1.2.3.4" || got.body["originTypeStr"] != "rtmp_push" || got.header.Get("X-VHOST") != media.DefaultVhost {
		t.Errorf("体或头不对: %v %v", got.body, got.header)
	}
	if !opt.EnableHLS || !opt.EnableMP4 || opt.MP4MaxSecond != 30 || opt.ContinuePushMS != 1500 || opt.StreamReplace != "new/name" || opt.MaxTrack != 3 {
		t.Errorf("选项没被覆盖: %+v", opt)
	}
	def := media.NewProtocolOption(c.cfg.Snapshot())
	if opt.ModifyStamp != def.ModifyStamp || opt.EnableAudio != def.EnableAudio {
		t.Errorf("null 或没写的字段应保持默认: %+v", opt)
	}
}

// TestPublishProtocolField 会话设置了 Protocol 时体里的 protocol 用它，不设置时用 schema。
func TestPublishProtocolField(t *testing.T) {
	env := mediaHookEnv(t, nil)
	c, r := env.c, env.r
	info := testInfo()
	info.Protocol = "rtsps"
	if _, err := c.Publish(context.Background(), info, media.OriginRTSPPush, testSession); err != nil {
		t.Fatal(err)
	}
	if r.at(0).body["protocol"] != "rtsps" {
		t.Errorf("protocol: %v", r.at(0).body["protocol"])
	}
}

// TestPublishRejectAndFailures 拒绝、超时、非 JSON、code 不是整数：都返回官方格式的错误，选项为默认；关闭开关或地址为空直接放行且不发请求。
func TestPublishRejectAndFailures(t *testing.T) {
	cases := map[string]struct {
		reply func(http.ResponseWriter)
		want  string
	}{
		"拒绝":       {textReply(200, `{"code":-1,"msg":"no"}`), "[auth failed]: code:-1 msg:\"no\""},
		"状态码":      {textReply(500, ``), "[bad http status code]:500"},
		"非 JSON":   {textReply(200, `nope`), "[parse json failed]:"},
		"code 非整数": {textReply(200, `{"code":"0"}`), "[json code]:code not int:"},
	}
	for name, tc := range cases {
		c := mediaClient(t, nil, tc.reply)
		opt, err := c.Publish(context.Background(), testInfo(), media.OriginRTMPPush, testSession)
		if err == nil || len(err.Error()) < len(tc.want) || err.Error()[:len(tc.want)] != tc.want {
			t.Errorf("%s: err=%v，期望前缀 %q", name, err, tc.want)
		}
		if opt.EnableHLS != media.NewProtocolOption(c.cfg.Snapshot()).EnableHLS {
			t.Errorf("%s: 失败时选项应是默认", name)
		}
	}
	for _, off := range []map[string]string{{"hook.enable": "0"}, {"hook.on_publish": ""}} {
		env := mediaHookEnv(t, off)
		c, r := env.c, env.r
		if _, err := c.Publish(context.Background(), testInfo(), media.OriginRTMPPush, testSession); err != nil || r.count() != 0 {
			t.Errorf("关闭时应放行且不发请求: %v %d", err, r.count())
		}
	}
}

// TestPublishTimeout 接收器超过 hook.timeoutSec 不回复时返回网络错误。
func TestPublishTimeout(t *testing.T) {
	slow := func(w http.ResponseWriter) { time.Sleep(1500 * time.Millisecond); okReply(w) }
	c := mediaClient(t, map[string]string{"hook.timeoutSec": "0.3"}, slow)
	if _, err := c.Publish(context.Background(), testInfo(), media.OriginRTMPPush, testSession); err == nil || err.Error()[:13] != "[network err]" {
		t.Errorf("应是网络错误: %v", err)
	}
}

// TestPlayAndFlowReport on_play 的体字段和放行、拒绝；on_flow_report 的体字段，失败不影响调用方。
func TestPlayAndFlowReport(t *testing.T) {
	env := mediaHookEnv(t, nil, textReply(200, `{"code":0}`), textReply(200, `{"code":-1,"msg":"deny"}`))
	c, r := env.c, env.r
	if err := c.Play(context.Background(), testInfo(), testSession); err != nil {
		t.Fatal(err)
	}
	if err := c.Play(context.Background(), testInfo(), testSession); err == nil {
		t.Error("code 非 0 应拒绝")
	}
	wantKeys(t, "on_play", r.at(0).body, "schema", "protocol", "vhost", "app", "stream", "params", "ip", "port", "id")
	c.FlowReport(context.Background(), testInfo(), testSession, 2048, 12, true)
	r.waitN(t, 3)
	b := r.at(2).body
	wantKeys(t, "on_flow_report", b, "schema", "protocol", "vhost", "app", "stream", "params", "ip", "port", "id", "totalBytes", "duration", "player")
	if b["totalBytes"] != json.Number("2048") || b["duration"] != json.Number("12") || b["player"] != true {
		t.Errorf("流量字段: %v", b)
	}
}

// TestFlowThreshold 阈值是 general.flowThreshold KB，刚好等于阈值也要上报；阈值为 0 时任何流量都上报。
func TestFlowThreshold(t *testing.T) {
	c := mediaClient(t, map[string]string{"general.flowThreshold": "2"})
	for bytes, want := range map[uint64]bool{0: false, 2047: false, 2048: true, 1 << 30: true} {
		if got := c.FlowThresholdReached(bytes); got != want {
			t.Errorf("%d 字节: %v，期望 %v", bytes, got, want)
		}
	}
	c0 := mediaClient(t, map[string]string{"general.flowThreshold": "0"})
	if !c0.FlowThresholdReached(0) {
		t.Error("阈值 0 时应总是上报")
	}
}

// TestSchemaAllowed 过滤串按 / 分隔、去首尾空白、忽略空项；没有有效项表示全部放行。
func TestSchemaAllowed(t *testing.T) {
	cases := []struct {
		list, schema string
		want         bool
	}{
		{"", "rtmp", true},
		{" / ", "rtmp", true},
		{"rtmp", "rtmp", true},
		{"rtsp/rtmp", "rtmp", true},
		{" rtsp / rtmp ", "rtmp", true},
		{"rtsp", "rtmp", false},
		{"rtsp//", "rtmp", false},
		{"hls", "hls.fmp4", false},
	}
	for _, tc := range cases {
		if got := schemaAllowed(tc.list, tc.schema); got != tc.want {
			t.Errorf("schemaAllowed(%q, %q) = %v", tc.list, tc.schema, got)
		}
	}
}

// registerStream 注册一路流到注册表，返回它。
func registerStream(t *testing.T, reg *media.Registry, schema, stream string) *media.Source {
	t.Helper()
	src := media.NewSource(schema, media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: stream, Params: "p=1"}, false, nil)
	if err := reg.Register(src); err != nil {
		t.Fatal(err)
	}
	return src
}

// TestStreamChangedBody 注册时体是整份流对象加 regist=true，注销时只有名字加 regist=false；不在过滤列表里的协议不发送。
func TestStreamChangedBody(t *testing.T) {
	env := mediaHookEnv(t, map[string]string{"hook.stream_changed_schemas": "rtsp/rtmp"})
	c, r := env.c, env.r
	reg := media.NewRegistry(nil)
	stop := c.BindMedia(context.Background(), reg)
	defer stop()
	hls := media.NewSource("hls", media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "ignored"}, false, nil)
	c.StreamChanged(context.Background(), true, hls) // 同步调用：返回时请求要么已发出、要么被过滤
	if r.count() != 0 {
		t.Fatalf("hls 应被过滤，实际收到 %d 个请求", r.count())
	}
	src := registerStream(t, reg, "rtmp", "a")
	r.waitN(t, 1)
	reg.Unregister(src)
	r.waitN(t, 2)
	reg0, unreg := r.at(0).body, r.at(1).body
	if reg0["regist"] != true || reg0["schema"] != "rtmp" || reg0["originTypeStr"] == nil || reg0["tracks"] == nil || reg0["readerCount"] == nil {
		t.Errorf("注册体应是整份流对象: %v", reg0)
	}
	wantKeys(t, "注销体", unreg, "schema", "vhost", "app", "stream", "params", "regist")
	if unreg["regist"] != false || unreg["stream"] != "a" || unreg["params"] != "p=1" {
		t.Errorf("注销体: %v", unreg)
	}
	if reg.Unregister(src) {
		t.Error("重复注销应返回 false（不发布事件，也就不会再发 Hook）")
	}
}

// noneReaderSource 返回一路带指定来源类型的流。
func noneReaderSource(typ media.OriginType) *media.Source {
	src := media.NewSource("rtmp", media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "s"}, false, nil)
	src.SetOrigin(typeOrigin(typ))
	return src
}

// typeOrigin 是只有类型的来源。
type typeOrigin media.OriginType

// Type 返回来源类型。
func (o typeOrigin) Type() media.OriginType { return media.OriginType(o) }

// URL 返回空串。
func (o typeOrigin) URL() string { return "" }

// Sock 没有连接信息。
func (o typeOrigin) Sock() *media.SockInfo { return nil }

// Close 总是成功。
func (o typeOrigin) Close() bool { return true }

// TestStreamNoneReader close 为真才关流；假、缺失、字符串、数字 0 不关；数字非 0 关；auto_close 时不处理响应；Hook 失败不关。
func TestStreamNoneReader(t *testing.T) {
	cases := []struct {
		reply     string
		autoClose bool
		want      bool
	}{
		{`{"code":0,"close":true}`, false, true},
		{`{"code":0,"close":false}`, false, false},
		{`{"code":0}`, false, false},
		{`{"code":0,"close":"true"}`, false, false},
		{`{"code":0,"close":0}`, false, false},
		{`{"code":0,"close":2}`, false, true},
		{`{"code":0,"close":true}`, true, false},
		{`{"code":1,"close":true}`, false, false},
	}
	for _, tc := range cases {
		env := mediaHookEnv(t, nil, textReply(200, tc.reply))
		c, r := env.c, env.r
		if got := c.StreamNoneReader(context.Background(), noneReaderSource(media.OriginRTMPPush), tc.autoClose); got != tc.want {
			t.Errorf("%s autoClose=%v: 得到 %v，期望 %v", tc.reply, tc.autoClose, got, tc.want)
		}
		wantKeys(t, "on_stream_none_reader", r.at(0).body, "schema", "vhost", "app", "stream", "params")
	}
}

// TestStreamNotFound close 为真关播放；edge=1 不发 Hook 直接关；Hook 失败不关；开关关闭不发请求也不关。
func TestStreamNotFound(t *testing.T) {
	env := mediaHookEnv(t, nil, textReply(200, `{"code":0,"close":true}`), textReply(200, `{"code":0}`), textReply(500, ``))
	c, r := env.c, env.r
	if !c.StreamNotFound(context.Background(), testInfo(), testSession) || c.StreamNotFound(context.Background(), testInfo(), testSession) {
		t.Error("close 真假处理不对")
	}
	if c.StreamNotFound(context.Background(), testInfo(), testSession) {
		t.Error("Hook 失败不应关闭")
	}
	wantKeys(t, "on_stream_not_found", r.at(0).body, "schema", "protocol", "vhost", "app", "stream", "params", "ip", "port", "id")
	edge := testInfo()
	edge.Params = "edge=1&x=2"
	before := r.count()
	if !c.StreamNotFound(context.Background(), edge, testSession) || r.count() != before {
		t.Error("edge=1 应不发 Hook 直接关")
	}
	envOff := mediaHookEnv(t, map[string]string{"hook.enable": "0"})
	off, r2 := envOff.c, envOff.r
	if off.StreamNotFound(context.Background(), testInfo(), testSession) || r2.count() != 0 {
		t.Error("关闭时不应发请求也不关")
	}
}

// TestClusterDisablesHooks 回源时缺流和拉流无人通知被禁用，本地推流仍根据无人通知响应决定关流。
func TestClusterDisablesHooks(t *testing.T) {
	env := mediaHookEnv(t, map[string]string{"cluster.origin_url": "rtmp://origin/%s/%s; "}, textReply(200, `{"code":0,"close":true}`))
	c, r := env.c, env.r
	ctx := context.Background()
	if c.StreamNotFound(ctx, testInfo(), testSession) {
		t.Error("集群下找不到流不应由 Hook 关播放")
	}
	if !c.StreamNoneReader(ctx, noneReaderSource(media.OriginPull), false) {
		t.Error("集群下来源是拉流且无人观看应关流")
	}
	if c.StreamNoneReader(ctx, noneReaderSource(media.OriginPull), true) {
		t.Error("auto_close 时由上层关闭拉流")
	}
	if r.count() != 0 {
		t.Errorf("集群下不应发这两个 Hook: %d", r.count())
	}
	if !c.StreamNoneReader(ctx, noneReaderSource(media.OriginRTMPPush), false) || r.count() != 1 {
		t.Error("本地推流应发送无人回调并按响应关流")
	}
	blank := mediaClient(t, map[string]string{"cluster.origin_url": " ; "})
	if blank.clustered() {
		t.Error("只有空白的地址不算开启集群")
	}
}

// TestBindMediaNotFound 先播后推：找不到流时发 on_stream_not_found，响应 close 为真就让等待立即结束；
// 响应不关时等到流注册后返回它。
func TestBindMediaNotFound(t *testing.T) {
	env := mediaHookEnv(t, map[string]string{"general.maxStreamWaitMS": "3000"}, textReply(200, `{"code":0,"close":true}`), textReply(200, `{"code":0}`))
	c, r := env.c, env.r
	reg := media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfig{MaxStreamWait: 3 * time.Second} })
	defer c.BindMedia(context.Background(), reg)()
	info := testInfo()
	start := time.Now()
	if reg.FindWait(context.Background(), info, &media.SockInfo{PeerIP: "9.9.9.9", PeerPort: 1, Identifier: "x"}) != nil {
		t.Fatal("close 为真应返回 nil")
	}
	if time.Since(start) > 2*time.Second {
		t.Error("close 为真应立即结束等待")
	}
	if b := r.at(0).body; b["ip"] != "9.9.9.9" || b["id"] != "x" {
		t.Errorf("会话信息没带上: %v", b)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r.waitN(t, 2)
		registerStream(t, reg, "rtmp", "s1")
	}()
	if reg.FindWait(context.Background(), info, nil) == nil {
		t.Error("流注册后应返回它")
	}
	wg.Wait()
}

// TestJSONStringConversions 响应字段按 jsoncpp asString 规则转字符串：整数、布尔、字符串、小数、大整数；null 和容器不转。
func TestJSONStringConversions(t *testing.T) {
	v, err := jsonx.Parse([]byte(`{"i":7,"neg":-3,"b":true,"s":"x","f":1.5,"tenth":0.1,"whole":2.0,"exp":1e2,"big":18446744073709551615,"huge":1e30,"n":null,"o":{},"a":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	numbers, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("不是对象: %T", v)
	}
	got := responseStrings(numbers)
	want := map[string]string{
		"i": "7", "neg": "-3", "b": "true", "s": "x", "f": "1.5", "tenth": "0.10000000000000001",
		"whole": "2.0", "exp": "100.0", "big": "18446744073709551615", "huge": "1e+30",
	}
	if len(got) != len(want) {
		t.Errorf("键个数不对: %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q，期望 %q", k, got[k], v)
		}
	}
}

// TestAsBool close 字段按 jsoncpp asBool：布尔原样，数字非零为真，其余为假。
func TestAsBool(t *testing.T) {
	cases := map[string]bool{`true`: true, `false`: false, `1`: true, `0`: false, `0.0`: false, `-1`: true, `0.5`: true, `null`: false, `"true"`: false, `[]`: false, `{}`: false}
	for text, want := range cases {
		v, err := jsonx.Parse([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		if got := asBool(v); got != want {
			t.Errorf("asBool(%s) = %v", text, got)
		}
	}
	if asBool(nil) {
		t.Error("缺失字段应为假")
	}
}

// TestMediaHooksConcurrent 多路并发触发各类回调（-race 下不能有数据竞争），hook_index 不重复。
func TestMediaHooksConcurrent(t *testing.T) {
	env := mediaHookEnv(t, nil)
	c, r := env.c, env.r
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Publish(context.Background(), testInfo(), media.OriginRTMPPush, testSession); err != nil {
				t.Error(err)
			}
			if err := c.Play(context.Background(), testInfo(), testSession); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for i := range r.count() {
		idx := r.at(i).body["hook_index"].(json.Number).String()
		if seen[idx] {
			t.Fatalf("hook_index %s 重复", idx)
		}
		seen[idx] = true
	}
	if len(seen) != 40 {
		t.Errorf("应收到 40 个请求: %d", len(seen))
	}
}

// TestRtpServerTimeout on_rtp_server_timeout：体里的字段、类型和官方一致；没配置地址时不发。
func TestRtpServerTimeout(t *testing.T) {
	r := newReceiver(t)
	conf := map[string]string{"hook.enable": "1", "hook.retry": "0", "hook.timeoutSec": "1"}
	New(newConfig(t, conf), nil).RtpServerTimeout(context.Background(), 30000, testInfo().MediaTuple, 1, true, 77)
	if r.count() != 0 {
		t.Fatal("没配地址不应发送")
	}
	conf["hook.on_rtp_server_timeout"] = r.srv.URL + "/on_rtp_server_timeout"
	New(newConfig(t, conf), nil).RtpServerTimeout(context.Background(), 30000, testInfo().MediaTuple, 1, true, 77)
	r.waitN(t, 1)
	got := r.at(0).body
	wantKeys(t, "on_rtp_server_timeout", got, "local_port", "vhost", "app", "stream_id", "tcp_mode", "re_use_port", "ssrc")
	if fmt.Sprint(got["local_port"]) != "30000" || fmt.Sprint(got["tcp_mode"]) != "1" || fmt.Sprint(got["ssrc"]) != "77" || got["re_use_port"] != true || got["stream_id"] != testInfo().Stream {
		t.Fatalf("体不对：%#v", got)
	}
}

// TestRtspRealmAndAuth 核对取域和取密的实际请求与回复，避免只比字段名而漏掉错误值。
func TestRtspRealmAndAuth(t *testing.T) {
	replyFunc := func(w http.ResponseWriter) {
		if _, err := w.Write([]byte(`{"code":0,"realm":"testrealm","encrypted":true,"passwd":"mypassword"}`)); err != nil {
			t.Logf("Write: %v", err)
		}
	}
	r := newReceiver(t, replyFunc, replyFunc)
	conf := map[string]string{
		"hook.enable":        "1",
		"hook.retry":         "0",
		"hook.timeoutSec":    "1",
		"hook.on_rtsp_realm": r.srv.URL + "/on_rtsp_realm",
		"hook.on_rtsp_auth":  r.srv.URL + "/on_rtsp_auth",
	}
	cli := New(newConfig(t, conf), nil)
	sess := Session{IP: "127.0.0.1", Port: 554, ID: "sess1"}
	realm := cli.RtspRealm(t.Context(), testInfo(), sess)
	if realm != "testrealm" {
		t.Fatalf("realm 期望 testrealm，实际 %s", realm)
	}
	wantRealmKeys := []string{"app", "id", "ip", "params", "port", "protocol", "schema", "stream", "vhost"}
	wantKeys(t, "on_rtsp_realm", r.at(0).body, wantRealmKeys...)

	authRes, err := cli.RtspAuth(t.Context(), testInfo(), sess, realm, "admin", false)
	if err != nil || !authRes.Encrypted || authRes.Passwd != "mypassword" {
		t.Fatalf("authRes 解析不对: %+v, err: %v", authRes, err)
	}
	wantKeys(t, "on_rtsp_auth", r.at(1).body, append(wantRealmKeys, "user_name", "must_no_encrypt", "realm")...)
	if body := r.at(1).body; body["must_no_encrypt"] != false || body["user_name"] != "admin" || body["realm"] != realm {
		t.Fatalf("Digest 请求的明文标志或身份字段错误：%v", body)
	}

	failRes, err := cli.RtspAuth(t.Context(), testInfo(), sess, UnAuthedRealm, "admin", false)
	if err == nil {
		t.Fatal("UnAuthedRealm 应直接失败")
	}
	if len(failRes.Passwd) != 12 || failRes.Encrypted {
		t.Fatalf("失败时期望返回 12 位未加密随机错误密码: %+v", failRes)
	}
}

// TestRtspAuthFallback 确认未启用和地址为空时都返回错误并生成随机错密码，避免复用上一次凭据。
func TestRtspAuthFallback(t *testing.T) {
	for _, enabled := range []string{"0", "1"} {
		t.Run("enabled="+enabled, func(t *testing.T) {
			t.Parallel()
			cli := New(newConfig(t, map[string]string{"hook.enable": enabled, "hook.on_rtsp_auth": "", "hook.on_rtsp_realm": ""}), nil)
			if realm := cli.RtspRealm(t.Context(), testInfo(), Session{}); realm != "" {
				t.Fatalf("预期空域，得到 %q", realm)
			}
			var previous string
			for range 2 {
				res, err := cli.RtspAuth(t.Context(), testInfo(), Session{}, "testrealm", "admin", true)
				if err == nil || res.Encrypted || len(res.Passwd) != 12 || res.Passwd == previous {
					t.Fatalf("未按预期生成随机错密码，错误为 %v", err)
				}
				previous = res.Passwd
			}
		})
	}
}

// TestStreamChangedRTMPOrigin 验证 RTSP 注册通知保留推流来源，防止客户端把输出地址当成输入。
func TestStreamChangedRTMPOrigin(t *testing.T) {
	env := mediaHookEnv(t, map[string]string{"hook.stream_changed_schemas": "rtsp"})
	tuple := media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "owl11"}
	for i, tc := range []struct {
		origin media.OriginType
		want   string
	}{
		{media.OriginRTMPPush, "rtmp://__defaultVhost__/live/owl11"},
		{media.OriginRTSPPush, "rtsp://__defaultVhost__/live/owl11"},
	} {
		src := media.NewSource(media.SchemaRTSP, tuple, false, nil)
		src.SetOrigin(typeOrigin(tc.origin))
		env.c.StreamChanged(t.Context(), true, src)
		body := env.r.at(i).body
		if body["originUrl"] != tc.want || body["schema"] != "rtsp" {
			t.Errorf("来源 %v，期望 %s，实际 %v", tc.origin, tc.want, body)
		}
	}
}

// snapshotURLOrigin 声明注册通知要在事件发生时生成，来源地址可以在事件之后被改掉。
type snapshotURLOrigin struct {
	typeOrigin
	url atomic.Value
}

// URL 返回当前的来源地址。
func (o *snapshotURLOrigin) URL() string { s, _ := o.url.Load().(string); return s }

// SnapshotOnChange 声明内容在事件里立刻生成。
func (o *snapshotURLOrigin) SnapshotOnChange() bool { return true }

// TestStreamChangedSnapshotAtEvent 声明了 SnapshotOnChange 的来源，注册通知的内容取事件发生那一刻的状态：
// 事件之后（同一个事件的后续订阅者里）来源地址被改掉，通知里仍是事件当时的值。
// 内容如果拖到后台协程里才生成，就会读到改后的值；重复多轮，让后台协程有足够机会赶在改动之前或之后运行。
func TestStreamChangedSnapshotAtEvent(t *testing.T) {
	const rounds = 50
	env := mediaHookEnv(t, map[string]string{"hook.stream_changed_schemas": "rtmp"})
	reg := media.NewRegistry(nil)
	defer env.c.BindMedia(t.Context(), reg)()
	var current atomic.Pointer[snapshotURLOrigin]
	// 在 BindMedia 之后订阅：BindMedia 的订阅者先执行，这里再把来源地址改成「事件之后」的值。
	reg.Changed.Subscribe(func(e media.ChangedEvent) {
		if o := current.Load(); e.Regist && o != nil {
			o.url.Store("rtmp://after-event")
		}
	})
	for i := range rounds {
		o := &snapshotURLOrigin{typeOrigin: typeOrigin(media.OriginRTMPPush)}
		o.url.Store("rtmp://at-event")
		current.Store(o)
		src := media.NewSource(media.SchemaRTMP, media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: fmt.Sprintf("snap%d", i)}, false, nil)
		src.SetOrigin(o)
		if err := reg.Register(src); err != nil {
			t.Fatal(err)
		}
	}
	env.r.waitN(t, rounds)
	for i := range rounds {
		if got := env.r.at(i).body["originUrl"]; got != "rtmp://at-event" {
			t.Fatalf("第 %d 条通知的 originUrl = %v，期望事件当时的 rtmp://at-event", i, got)
		}
	}
}
