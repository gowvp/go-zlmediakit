package conformance

import (
	"crypto/md5"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// 这四个接口都走 secret 校验，只有列表可以省略 key。
const (
	pusherAdd   = "addStreamPusherProxy"
	pusherDel   = "delStreamPusherProxy"
	pusherGet   = "getProxyPusherInfo"
	pusherList  = "listStreamPusherProxy"
	pusherVhost = "__defaultVhost__"
)

// pusherHTTP 对照完整响应，只消除未登录访问时随机生成的 cookie 和过期时间。
func pusherHTTP(c *harness.Case, req harness.Request, rules ...harness.Rule) harness.Response {
	return c.HTTP(req, append(rules, optionalRules(append(apiCommonRules(), wrongSecretRules()...))...)...)
}

// TestPusherProxyErrors 逐项缺参、鉴权和查空，确认失败的任务没有进入列表。
func TestPusherProxyErrors(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true})

	for _, name := range []string{pusherAdd, pusherDel, pusherList, pusherGet} {
		for _, sec := range []string{"", "secret=bad&"} {
			pusherHTTP(c, harness.Request{Method: "GET", Target: "/index/api/" + name + "?" + sec + "schema=rtmp&vhost=v&app=a&stream=s&dst_url=b&key=k"})
		}
		pusherHTTP(c, harness.API(name))
		if name != pusherAdd {
			pusherHTTP(c, harness.API(name, "key", ""))
			pusherHTTP(c, harness.API(name, "key", "nokey"))
		}
	}
	args := []string{"schema", "rtmp", "vhost", pusherVhost, "app", "live", "stream", "未知", "dst_url", "rtmp://127.0.0.1/live/o"}
	for i := 0; i < len(args); i += 2 {
		pusherHTTP(c, harness.API(pusherAdd, append(args[:i:i], args[i+2:]...)...))
	}
	for _, pair := range [][2]string{{"rtmp", args[9]}, {"rtsp", "rtsp://127.0.0.1/live/o"}, {"foo", "bad url"}, {"rtmp", "bad url"}} {
		args[1], args[9] = pair[0], pair[1]
		pusherHTTP(c, harness.API(pusherAdd, append(args, "timeout_sec", "-5", "rtp_type", "9", "retry_count", "abc")...))
	}
	pusherHTTP(c, harness.API(pusherList))
}

// TestPusherProxyRelay 由 FFmpeg 推入真实双轨流，再经推流代理发到独立的流名，最后从接收端解码。
func TestPusherProxyRelay(t *testing.T) {
	harness.RequireFFmpeg(t)
	hook := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "创建和删除 live/in9 的转推", Start: harness.StartOptions{Hook: hook, HookNames: []string{"on_publish"}}})
	s := c.Server()
	src, err := harness.PushRTMP(t.Context(), "rtmp://"+harness.ServerAddr(s, s.Ports().RTMP)+"/live/in9", harness.StreamSpec{Video: "h264", Audio: "aac", FPS: 25})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := src.Stop(); err != nil {
			t.Errorf("停止源 %v", err)
		}
	}()
	if ok, tracks := waitMediaInfoTracks(s, "in9"); !ok || len(tracks) != 2 {
		t.Fatalf("输入未就绪 %s", src.Logs())
	}
	// 远端拒连会立即清掉任务，即使 retry_count 大于零也不应留下代理。
	pusherHTTP(c, harness.API(pusherAdd, "schema", "rtmp", "vhost", pusherVhost, "app", "live", "stream", "in9", "dst_url", "rtmp://127.0.0.1:1/live/x", "retry_count", "1"))
	pusherHTTP(c, harness.API(pusherList))
	for i, protocol := range []string{"rtmp", "rtsp", "rtsp"} {
		relayPusher(t, c, hook, i, protocol)
	}
}

// relayPusher 按实际端口验证目标 URL 和摘要，重复添加只能有一次发布，重复删除必须返回 false。
// 允许超长：保持一个目标的接口顺序、接收端观测和清理在同一处。
func relayPusher(t *testing.T, c *harness.Case, hook *harness.HookServer, i int, protocol string) {
	t.Helper()
	s := c.Server()
	port := s.Ports().RTSP
	if protocol == "rtmp" {
		port = s.Ports().RTMP
	}
	name := fmt.Sprintf("out9%d", i)
	dst := protocol + "://" + harness.ServerAddr(s, port) + "/live/" + name
	key := fmt.Sprintf("%s/%s/live/in9/%x", protocol, pusherVhost, md5.Sum([]byte(dst)))
	c.SetVar("dst", dst)
	c.SetVar("escapedDst", url.QueryEscape(dst))
	c.SetVar("pusherKey", key)
	c.SetVar("escapedKey", url.QueryEscape(key))
	add := harness.API(pusherAdd, "schema", protocol, "vhost", pusherVhost, "app", "live", "stream", "in9", "rtp_type", fmt.Sprint(max(i-1, 0)))
	add.Target += "&dst_url={{escapedDst}}"
	for range 2 {
		pusherHTTP(c, add, harness.Rule{In: harness.InBody, Path: "data.key", Equals: "{{pusherKey}}", Reason: "目标端口会改变地址摘要，按运行时地址精确计算"})
	}
	calls, err := hook.WaitFor("/index/hook/on_publish", i+2, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var pub struct{ Schema, Stream string }
	if err := json.Unmarshal(calls[i+1].Body, &pub); err != nil || pub.Schema != protocol || pub.Stream != name {
		t.Fatalf("转推 Hook %v %s", err, calls[i+1].Body)
	}
	if ok, tracks := waitMediaInfoTracks(s, name); !ok || len(tracks) != 2 {
		t.Fatalf("未收到双轨 %v", tracks)
	}
	if list := shellAPI(t, s, "getMediaList", "schema", protocol, "app", "live", "stream", name); list["data"] == nil {
		t.Fatalf("未登记 %v", list)
	}
	probeLive(t, "rtsp://"+harness.ServerAddr(s, s.Ports().RTSP)+"/live/"+name, "tcp")
	req := func(api string) harness.Request { r := harness.API(api); r.Target += "&key={{escapedKey}}"; return r }
	// 官方 Socket 在第一次查询时才启用计数，此后确认有实际写入。
	first := pusherHTTP(c, req(pusherGet), harness.Rule{In: harness.InBody, Path: "data.url", Equals: "{{dst}}", Reason: "接收端口动态分配"}, harness.Rule{In: harness.InBody, Path: "data.liveSecs", Shape: "[0-9]+", Tag: "livesecs", Reason: "解码完成时间不固定"}, ignoredNumberBodyLengthRule("在线时长"))
	if n, ok := first.JSONString("data.totalBytes"); !ok || n != "0" {
		t.Fatalf("首次统计 %s", first.Body)
	}
	shellWaitFor(t, "首次查询后有实际写入", func() bool {
		data, ok := shellAPI(t, s, pusherGet, "key", key)["data"].(map[string]any)
		if !ok {
			return false
		}
		n, ok := data["totalBytes"].(float64)
		return ok && n > 0
	})
	info := pusherHTTP(c, req(pusherGet), pusherRules("data.")...)
	if count, ok := info.JSONString("data.totalBytes"); !ok || count == "0" {
		t.Fatalf("发送统计为空 %s", info.Body)
	}
	pusherHTTP(c, harness.API(pusherList), pusherRules("data[0].")...)
	pusherHTTP(c, req(pusherList), pusherRules("data[0].")...)
	pusherHTTP(c, req(pusherDel))
	pusherHTTP(c, req(pusherDel))
	pusherHTTP(c, req(pusherGet))
	pusherHTTP(c, harness.API(pusherList))
}

// pusherRules 保留所有固定字段；采样时刻影响字节数、速率、在线时长和响应长度。
func pusherRules(path string) []harness.Rule {
	rules := []harness.Rule{
		{In: harness.InBody, Path: path + "url", Equals: "{{dst}}", Reason: "接收端端口按用例动态分配"},
		ignoredNumberBodyLengthRule("实时统计"),
	}
	if strings.Contains(path, "[") {
		rules = append(rules, harness.Rule{In: harness.InBody, Path: path + "key", Equals: "{{pusherKey}}", Reason: "根据实际接收地址精确计算摘要"})
	}
	for _, f := range []string{"liveSecs", "bytesSpeed", "totalBytes"} {
		rules = append(rules, harness.Rule{In: harness.InBody, Path: path + f, Shape: "[0-9]+", Tag: strings.ToLower(f), Reason: "采样时刻与推流量随机器负载变化"})
	}
	return rules
}
