package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// streamProxyRules 过滤响应头中的随机 Cookie 与 Date。
func streamProxyRules() []harness.Rule {
	return optionalRules(append(apiCommonRules(), wrongSecretRules()...))
}

// TestStreamProxy_args 覆盖 addStreamProxy、delStreamProxy、listStreamProxy 的参数校验与错误分支。
func TestStreamProxy_args(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestStreamProxy_args"})
	rules := streamProxyRules()

	c.Note("addStreamProxy 不带任何参数")
	c.HTTP(harness.API("addStreamProxy"), rules...)

	c.Note("addStreamProxy 缺 url")
	c.HTTP(harness.API("addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", "test"), rules...)

	c.Note("addStreamProxy 不支持的协议")
	c.HTTP(harness.API("addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", "test", "url", "foo://127.0.0.1/x"), rules...)

	c.Note("addStreamProxy 连接被拒绝")
	c.HTTP(harness.API("addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", "test", "url", "rtsp://127.0.0.1:1/live/x"), rules...)

	c.Note("delStreamProxy 不带 key")
	c.HTTP(harness.API("delStreamProxy"), rules...)

	c.Note("delStreamProxy key 不存在")
	c.HTTP(harness.API("delStreamProxy", "key", "none/none/none"), rules...)

	c.Note("listStreamProxy 空列表")
	c.HTTP(harness.API("listStreamProxy"), rules...)

	c.Note("pauseStream 非 JSON 格式")
	c.HTTP(harness.API("pauseStream", "vhost", "v", "app", "a", "stream", "s"), rules...)

	c.Note("seekStream 非 JSON 格式")
	c.HTTP(harness.API("seekStream", "vhost", "v", "app", "a", "stream", "s"), rules...)

	c.Note("setStreamSpeed 非 JSON 格式")
	c.HTTP(harness.API("setStreamSpeed", "vhost", "v", "app", "a", "stream", "s", "speed", "1.0"), rules...)

	for _, name := range []string{"addStreamProxy", "delStreamProxy", "listStreamProxy", "getProxyInfo"} {
		c.Note(name + " 错误 secret")
		c.HTTP(harness.Request{Method: "GET", Target: "/index/api/" + name + "?secret=bad&key=k&vhost=v&app=a&stream=s&url=rtsp://127.0.0.1/x"}, rules...)
	}
}

// proxyFailure 让首次拉流稳定地失败，便于检查保留、查询和删除是否指向同一个实例。
func proxyFailure() harness.Request {
	return harness.API("addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", "forced",
		"url", "rtsp://127.0.0.1:1/live/x", "force", "1")
}

// TestStreamProxy_force 检查失败代理的完整接口返回，包括状态类型、重试字段和重复删除。
func TestStreamProxy_force(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestStreamProxy_force", Mutates: "保留并删除失败的代理"})
	rules := streamProxyRules()
	const key = "__defaultVhost__/live/forced"
	for _, req := range []harness.Request{
		harness.API("listStreamProxy", "key", "nokey"),
		proxyFailure(), proxyFailure(),
		harness.API("listStreamProxy"), harness.API("listStreamProxy", "key", key),
		harness.API("getProxyInfo", "key", key),
		harness.API("delStreamProxy", "key", key), harness.API("delStreamProxy", "key", key),
		harness.API("getProxyInfo", "key", key), harness.API("listStreamProxy"),
	} {
		c.HTTP(req, rules...)
	}
}

// TestStreamProxy_controls 对照鉴权、格式、必填项及已创建但尚未连接的代理。
func TestStreamProxy_controls(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestStreamProxy_controls", Mutates: "控制并删除离线代理"})
	rules := streamProxyRules()
	c.HTTP(proxyFailure(), rules...)
	for _, name := range []string{"pauseStream", "seekStream", "setStreamSpeed"} {
		req := harness.API(name)
		req.Method = "POST"
		req.Headers = []harness.Header{{Name: "Content-Type", Value: "application/json"}}
		req.Body = []byte(`{"vhost":"__defaultVhost__","app":"live","stream":"forced","speed":2,"position":10,"pause":true}`)
		for _, suffix := range []string{"", "?secret=bad", "?secret={{secret}}", "?secret={{secret}}"} {
			req.Target = "/index/api/" + name + suffix
			c.HTTP(req, rules...)
		}
		req.Body = []byte(`{"app":"live","stream":"forced"}`)
		c.HTTP(req, rules...)
		req.Body = []byte(`{"vhost":"v","app":"a","stream":"missing","speed":2}`)
		req.Headers[0].Value = "x-application/json"
		c.HTTP(req, rules...)
		req.Method = "PUT"
		req.Headers[0].Value = "application/json"
		c.HTTP(req, rules...)
		req = harness.API(name, "vhost", "v", "app", "a", "stream", "missing", "speed", "2")
		req.Headers = []harness.Header{{Name: "Content-Type", Value: "application/json"}}
		c.HTTP(req, rules...)
	}
	c.HTTP(harness.API("delStreamProxy", "key", "__defaultVhost__/live/forced"), rules...)
}

// TestStreamProxy_invalid 拒绝错误协议、错误密钥和缺少参数的请求，确保请求失败不会保留代理。
func TestStreamProxy_invalid(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestStreamProxy_invalid", NeedsLocal: true})
	rules := streamProxyRules()
	args := []string{"vhost", "v", "app", "a", "stream", "s", "url", "rtsp://127.0.0.1:1/live/x"}
	for i := 0; i < len(args); i += 2 {
		kv := append([]string{}, args[:i]...)
		c.HTTP(harness.API("addStreamProxy", append(kv, args[i+2:]...)...), rules...)
	}
	for _, name := range []string{"addStreamProxy", "delStreamProxy", "listStreamProxy", "getProxyInfo"} {
		c.HTTP(harness.Request{Method: "GET", Target: "/index/api/" + name}, rules...)
	}
	for _, raw := range []string{"", "rtmp://127.0.0.1:1/live/x", "http://127.0.0.1:1/live/x.m3u8", "http://127.0.0.1:1/live/x.ts", "http://127.0.0.1:1/live/x.flv"} {
		args[7] = raw
		c.HTTP(harness.API("addStreamProxy", args...), rules...)
	}
	c.HTTP(harness.API("listStreamProxy"), rules...)
}
