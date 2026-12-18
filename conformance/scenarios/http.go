// Package scenarios 放 HTTP 服务核心的对照用例：每个用例只描述“发什么请求”，
// 金样由官方版录制。同一份用例有两处使用：conformance 里对整个 MediaServer 跑（官方版录制、Go 版比对），
// internal/httpx 里对进程内的服务回放，两处用的是同一份金样。
package scenarios

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// wsKey 是 RFC 6455 示例里的 Sec-WebSocket-Key，对应的 Accept 是 s3pPLMBiTxaQ9kYGzzhZRbK+xOo=。
	wsKey = "dGhlIHNhbXBsZSBub25jZQ=="

	// unknownPath 是任何路由都不会处理的路径，用来看 HTTP 核心的兜底行为。
	unknownPath = "/not_exist_path"

	// wsPath 是不属于任何直播输出的普通路径，用来看 WebSocket 握手判断。
	wsPath = "/ws_not_supported"

	// keepAliveRequests 是同一条连接上连发的请求数；官方版没有按请求数关连接的逻辑，发 102 个就是要证明这一点。
	keepAliveRequests = 102
)

// Scenario 是一个具名的对照用例；Name 同时是金样文件名和黑盒测试函数名。
type Scenario struct {
	Name string
	Run  func(c *harness.Case)
}

// All 返回全部用例，顺序固定。
func All() []Scenario {
	return []Scenario{
		{"TestHTTP_notFound", notFound},
		{"TestHTTP_headNotFound", headNotFound},
		{"TestHTTP_postNotFound", postNotFound},
		{"TestHTTP_putNotFound", putNotFound},
		{"TestHTTP_deleteNotFound", deleteNotFound},
		{"TestHTTP_methodLowercase", methodLowercase},
		{"TestHTTP_methodTrace", methodTrace},
		{"TestHTTP_methodPatch", methodPatch},
		{"TestHTTP_chunkedBody", chunkedBody},
		{"TestHTTP_chunkedWithLength", chunkedWithLength},
		{"TestHTTP_connectionClose", connectionClose},
		{"TestHTTP_http10", http10},
		{"TestHTTP_http10TwoRequests", http10TwoRequests},
		{"TestHTTP_headTwoRequests", headTwoRequests},
		{"TestHTTP_expectContinue", expectContinue},
		{"TestHTTP_keepAliveManyRequests", keepAliveManyRequests},
		{"TestWS_plainPathWithKey", wsPlainPathWithKey},
		{"TestWS_missingKey", wsMissingKey},
		{"TestWS_emptyKey", wsEmptyKey},
		{"TestWS_badVersion", wsBadVersion},
		{"TestWS_keyOnly", wsKeyOnly},
		{"TestWS_keyIsNotBase64", wsKeyIsNotBase64},
		{"TestWS_protocolEchoed", wsProtocolEchoed},
		{"TestWS_lowercaseHeaderNames", wsLowercaseHeaderNames},
		{"TestWS_postWithKey", wsPostWithKey},
	}
}

// Find 按名字找用例。
func Find(name string) (Scenario, bool) {
	for _, s := range All() {
		if s.Name == name {
			return s, true
		}
	}
	return Scenario{}, false
}

// Run 按名字取出用例，对测试台按 ZLM_TARGET 选定的服务运行；名字不存在直接失败。
func Run(t *testing.T, name string) {
	t.Helper()
	s, ok := Find(name)
	if !ok {
		t.Fatalf("没有名为 %q 的对照用例", name)
	}
	s.Run(harness.NewCase(t, harness.CaseOptions{Name: name}))
}

// host 返回只有 Host 头的请求头，值由测试台展开成服务的 host:port。
func host(extra ...harness.Header) []harness.Header {
	return append([]harness.Header{{Name: "Host", Value: "{{host}}"}}, extra...)
}

// notFound 比对 404 页的响应头顺序与 Date 内置规则。
func notFound(c *harness.Case) {
	c.HTTP(harness.Request{Method: "GET", Target: unknownPath, Headers: host()})
}

// headNotFound 未被处理的 HEAD：官方版回 200，没有内容。
func headNotFound(c *harness.Case) {
	c.HTTP(harness.Request{Method: "HEAD", Target: unknownPath, Headers: host()})
}

// postNotFound 未被处理的 POST 带表单体：回 404，没有内容，也没有 Content-Type。
func postNotFound(c *harness.Case) {
	c.HTTP(harness.Request{
		Method: "POST", Target: unknownPath, Body: []byte("a=1&b=2"),
		Headers: host(harness.Header{Name: "Content-Type", Value: "application/x-www-form-urlencoded"}),
	})
}

// putNotFound 未被处理的 PUT：和 POST 走同一条路径。
func putNotFound(c *harness.Case) {
	c.HTTP(harness.Request{Method: "PUT", Target: unknownPath, Body: []byte("abc"), Headers: host()})
}

// deleteNotFound 未被处理的 DELETE：和 POST 走同一条路径。
func deleteNotFound(c *harness.Case) {
	c.HTTP(harness.Request{Method: "DELETE", Target: unknownPath, Headers: host()})
}

// methodLowercase 方法名区分大小写，小写的 get 不是已知方法，回 405 并关闭连接。
func methodLowercase(c *harness.Case) {
	c.HTTP(harness.Request{Method: "get", Target: unknownPath, Headers: host()})
}

// methodTrace TRACE 不在支持的方法里，回 405 并关闭连接。
func methodTrace(c *harness.Case) {
	c.HTTP(harness.Request{Method: "TRACE", Target: unknownPath, Headers: host()})
}

// methodPatch PATCH 不在支持的方法里，回 405 并关闭连接。
func methodPatch(c *harness.Case) {
	c.HTTP(harness.Request{Method: "PATCH", Target: unknownPath, Body: []byte("x"), Headers: host()})
}

// chunkedBody 请求体用分块传输：官方版不支持，回 501 并关闭连接。
func chunkedBody(c *harness.Case) {
	raw := "POST " + unknownPath + " HTTP/1.1\r\nHost: {{host}}\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n0\r\n\r\n"
	c.HTTP(harness.Request{Method: "POST", Target: unknownPath, Raw: []byte(raw)})
}

// chunkedWithLength 同时带 Transfer-Encoding 和 Content-Length：官方版回 400（请求走私防护）。
func chunkedWithLength(c *harness.Case) {
	raw := "POST " + unknownPath + " HTTP/1.1\r\nHost: {{host}}\r\nTransfer-Encoding: chunked\r\nContent-Length: 3\r\n\r\n3\r\nabc\r\n0\r\n\r\n"
	c.HTTP(harness.Request{Method: "POST", Target: unknownPath, Raw: []byte(raw)})
}

// connectionClose 请求头写 Connection: close：响应也写 close，且没有 Keep-Alive 头。
func connectionClose(c *harness.Case) {
	c.HTTP(harness.Request{Method: "GET", Target: unknownPath, Headers: host(harness.Header{Name: "Connection", Value: "close"})})
}

// http10 HTTP/1.0 请求：官方版仍回 HTTP/1.1 并保持长连接。
func http10(c *harness.Case) {
	c.HTTP(harness.Request{Method: "GET", Target: unknownPath, Version: "HTTP/1.0", Headers: host()})
}

// http10TwoRequests 同一条连接上连发两个 HTTP/1.0 请求：官方版两个响应都是 keep-alive，连接保持不关。
func http10TwoRequests(c *harness.Case) {
	conn := c.DialHTTP()
	req := harness.Request{Method: "GET", Target: unknownPath, Version: "HTTP/1.0", Headers: host()}
	c.HTTPOn(conn, req)
	c.HTTPOn(conn, req)
}

// headTwoRequests 同一条连接上连发两个 HEAD：官方版都回 200 且 keep-alive，连接保持不关。
func headTwoRequests(c *harness.Case) {
	conn := c.DialHTTP()
	req := harness.Request{Method: "HEAD", Target: unknownPath, Headers: host()}
	c.HTTPOn(conn, req)
	c.HTTPOn(conn, req)
}

// expectContinue 带 Expect: 100-continue：官方版不回 100，读完体直接给终态响应。
func expectContinue(c *harness.Case) {
	c.HTTP(harness.Request{
		Method: "POST", Target: unknownPath, Body: []byte("abc"),
		Headers: host(harness.Header{Name: "Expect", Value: "100-continue"}),
	})
}

// keepAliveManyRequests 同一条连接连发 102 个请求：官方版每个响应都是 keep-alive、max=100，
// 不会因为请求数到了 100 就关连接。只记录第 1 个和最后 1 个，中间的只检查状态码。
func keepAliveManyRequests(c *harness.Case) {
	conn := c.DialHTTP()
	req := harness.Request{Method: "GET", Target: unknownPath, Headers: host()}
	c.HTTPOn(conn, req)
	for i := 2; i < keepAliveRequests; i++ {
		if resp := c.HTTPOnUnrecorded(conn, req); resp.Status != 404 {
			c.Fatalf("第 %d 个请求的状态码 = %d，期望 404", i, resp.Status)
		}
	}
	c.HTTPOn(conn, req)
}

// wsHeaders 返回一组标准的 WebSocket 升级请求头，extra 里的头追加在后面。
func wsHeaders(extra ...harness.Header) []harness.Header {
	return host(append([]harness.Header{
		{Name: "Upgrade", Value: "websocket"},
		{Name: "Connection", Value: "Upgrade"},
		{Name: "Sec-WebSocket-Version", Value: "13"},
	}, extra...)...)
}

// wsGet 发一条 GET 请求并记录响应。
func wsGet(c *harness.Case, headers []harness.Header) {
	c.HTTP(harness.Request{Method: "GET", Target: wsPath, Headers: headers})
}

// wsPlainPathWithKey 普通路径带 Sec-WebSocket-Key：官方版回 501，响应头里带升级相关的头。
func wsPlainPathWithKey(c *harness.Case) {
	wsGet(c, wsHeaders(harness.Header{Name: "Sec-WebSocket-Key", Value: wsKey}))
}

// wsMissingKey 缺 Sec-WebSocket-Key：不当作 WebSocket，按普通 GET 处理（404）。
func wsMissingKey(c *harness.Case) { wsGet(c, wsHeaders()) }

// wsEmptyKey Sec-WebSocket-Key 为空：同样按普通 GET 处理。
func wsEmptyKey(c *harness.Case) {
	wsGet(c, wsHeaders(harness.Header{Name: "Sec-WebSocket-Key", Value: ""}))
}

// wsBadVersion Sec-WebSocket-Version 不是 13：官方版不检查版本，仍按 WebSocket 处理。
func wsBadVersion(c *harness.Case) {
	wsGet(c, host(
		harness.Header{Name: "Upgrade", Value: "websocket"},
		harness.Header{Name: "Connection", Value: "Upgrade"},
		harness.Header{Name: "Sec-WebSocket-Version", Value: "8"},
		harness.Header{Name: "Sec-WebSocket-Key", Value: wsKey},
	))
}

// wsKeyOnly 只有 Sec-WebSocket-Key、没有 Upgrade 和 Connection 头：官方版仍按 WebSocket 处理。
func wsKeyOnly(c *harness.Case) {
	wsGet(c, host(harness.Header{Name: "Sec-WebSocket-Key", Value: wsKey}))
}

// wsKeyIsNotBase64 Sec-WebSocket-Key 不是合法的 base64：官方版照样用原文计算 Accept。
func wsKeyIsNotBase64(c *harness.Case) {
	wsGet(c, wsHeaders(harness.Header{Name: "Sec-WebSocket-Key", Value: "not base64 \u4e2d\u6587!"}))
}

// wsProtocolEchoed Sec-WebSocket-Protocol 的整段值原样回显，不挑选子协议。
func wsProtocolEchoed(c *harness.Case) {
	wsGet(c, wsHeaders(
		harness.Header{Name: "Sec-WebSocket-Key", Value: wsKey},
		harness.Header{Name: "Sec-WebSocket-Protocol", Value: "chat, superchat"},
	))
}

// wsLowercaseHeaderNames 请求头名全小写也能识别（头名不区分大小写）。
func wsLowercaseHeaderNames(c *harness.Case) {
	wsGet(c, []harness.Header{
		{Name: "Host", Value: "{{host}}"},
		{Name: "upgrade", Value: "websocket"},
		{Name: "connection", Value: "Upgrade"},
		{Name: "sec-websocket-key", Value: wsKey},
	})
}

// wsPostWithKey 只有 GET 才判断 WebSocket：POST 带 key 按普通 POST 处理。
func wsPostWithKey(c *harness.Case) {
	c.HTTP(harness.Request{
		Method: "POST", Target: wsPath,
		Headers: wsHeaders(harness.Header{Name: "Sec-WebSocket-Key", Value: wsKey}, harness.Header{Name: "Content-Length", Value: "0"}),
	})
}

// Names 返回全部用例名，供测试核对“每个用例都有黑盒入口”。
func Names() []string {
	all := All()
	names := make([]string, len(all))
	for i, s := range all {
		names[i] = s.Name
	}
	return names
}
