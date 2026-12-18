package conformance

import (
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// 静态文件服务用例都对 www/ 下的真实文件发请求：官方版录制，Go 版比对同一份金样。
// 响应头里随运行变化的 Date、Server 由测试台内置规则处理，Content-Length、Content-Type、Content-Range 等逐项比对。

// staticCase 启动服务并带上配置覆盖项，name 是金样文件名。
func staticCase(t *testing.T, name string, overlays ...harness.ConfigOverlay) *harness.Case {
	t.Helper()
	return harness.NewCase(t, harness.CaseOptions{Name: name, Start: harness.StartOptions{ExtraOverlays: overlays}})
}

// httpOverlay 返回 [http] 章节的一个覆盖项。
func httpOverlay(key, value string) harness.ConfigOverlay {
	return harness.ConfigOverlay{Section: "http", Key: key, Value: value}
}

// getStatic 发一条 GET 请求并记录响应，extra 是额外的请求头。
func getStatic(c *harness.Case, target string, extra ...harness.Header) harness.Response {
	headers := append([]harness.Header{{Name: "Host", Value: "{{host}}"}}, extra...)
	return c.HTTP(harness.Request{Method: "GET", Target: target, Headers: headers}, accessCookieRules()...)
}

// hdr 构造一个请求头。
func hdr(name, value string) harness.Header { return harness.Header{Name: name, Value: value} }

// TestStatic_logoPng 二进制文件整体下载：Content-Type 按扩展名，带字符集；没有 Last-Modified。
func TestStatic_logoPng(t *testing.T) {
	getStatic(staticCase(t, "TestStatic_logoPng"), "/logo.png")
}

// TestStatic_html 文本文件的 Content-Type 与正文。
func TestStatic_html(t *testing.T) {
	getStatic(staticCase(t, "TestStatic_html"), "/readme/index.html")
}

// TestStatic_dirIndexSlash 目录以 / 结尾且里面有 index.html：直接回 index.html。
func TestStatic_dirIndexSlash(t *testing.T) {
	getStatic(staticCase(t, "TestStatic_dirIndexSlash"), "/readme/")
}

// TestStatic_dirIndexNoSlash 目录不以 / 结尾：同样回 index.html，不做跳转。
func TestStatic_dirIndexNoSlash(t *testing.T) {
	getStatic(staticCase(t, "TestStatic_dirIndexNoSlash"), "/readme")
}

// TestStatic_dirMenu 目录里没有 index 文件：回目录浏览页，条目按名字排序，带文件大小。
func TestStatic_dirMenu(t *testing.T) {
	getStatic(staticCase(t, "TestStatic_dirMenu"), "/webassist/js/")
}

// TestStatic_dirMenuNoSlash 目录不带 / 访问：条目链接带上目录名前缀。
func TestStatic_dirMenuNoSlash(t *testing.T) {
	getStatic(staticCase(t, "TestStatic_dirMenuNoSlash"), "/webassist/js")
}

// TestStatic_rootMenu 根目录的目录页：没有「root」「../」两项，没有 index 文件时列出 www 下全部内容。
func TestStatic_rootMenu(t *testing.T) {
	getStatic(staticCase(t, "TestStatic_rootMenu"), "/")
}

// TestStatic_dirMenuOff http.dirMenu=0 时目录页不可用，回 404 页。
func TestStatic_dirMenuOff(t *testing.T) {
	c := staticCase(t, "TestStatic_dirMenuOff", httpOverlay("dirMenu", "0"))
	getStatic(c, "/webassist/js/")
	getStatic(c, "/readme/")
}

// TestStatic_notFoundFile 文件不存在：404 页，内容取自 http.notFound。
func TestStatic_notFoundFile(t *testing.T) {
	getStatic(staticCase(t, "TestStatic_notFoundFile"), "/nothing/here.html")
}

// TestStatic_notFoundCustom http.notFound 改成自定义内容。
func TestStatic_notFoundCustom(t *testing.T) {
	c := staticCase(t, "TestStatic_notFoundCustom", httpOverlay("notFound", "custom 404 页面"))
	getStatic(c, "/nothing/here.html")
}

// TestStatic_charSet http.charSet 改成 gb2312：文件、目录页、404 的 Content-Type 都带新字符集。
func TestStatic_charSet(t *testing.T) {
	c := staticCase(t, "TestStatic_charSet", httpOverlay("charSet", "gb2312"))
	getStatic(c, "/readme/index.html")
	getStatic(c, "/webassist/js/")
	getStatic(c, "/nothing")
}

// rangeCases 是 Range 用例：金样名后缀和请求头的值。
var rangeCases = []struct{ name, value string }{
	{"first10", "bytes=0-9"},
	{"suffix5", "bytes=-5"},
	{"huge", "bytes=9999999-"},
	{"inverted", "bytes=5-2"},
	{"openEnd", "bytes=10-"},
	{"zeroEnd", "bytes=0-0"},
	{"single", "bytes=3-3"},
	{"multi", "bytes=0-1,3-4"},
	{"garbage", "bytes=abc"},
	{"otherUnit", "items=0-5"},
	{"overEnd", "bytes=0-99999999"},
	{"noDash", "bytes=5"},
	{"negativeStart", "bytes=-10-20"},
}

// 每种 Range 写法一个用例：官方版只取 bytes= 到第一个 - 之间和 - 之后的数字，终点为 0 表示到文件末尾。
// TestStatic_range_first10 验证 Range 写法 first10 的响应与官方版一致。
func TestStatic_range_first10(t *testing.T) { runRange(t, 0) }

// TestStatic_range_suffix5 验证 Range 写法 suffix5 的响应与官方版一致。
func TestStatic_range_suffix5(t *testing.T) { runRange(t, 1) }

// TestStatic_range_huge 验证 Range 写法 huge 的响应与官方版一致。
func TestStatic_range_huge(t *testing.T) { runRange(t, 2) }

// TestStatic_range_inverted 验证 Range 写法 inverted 的响应与官方版一致。
func TestStatic_range_inverted(t *testing.T) { runRange(t, 3) }

// TestStatic_range_openEnd 验证 Range 写法 openEnd 的响应与官方版一致。
func TestStatic_range_openEnd(t *testing.T) { runRange(t, 4) }

// TestStatic_range_zeroEnd 验证 Range 写法 zeroEnd 的响应与官方版一致。
func TestStatic_range_zeroEnd(t *testing.T) { runRange(t, 5) }

// TestStatic_range_single 验证 Range 写法 single 的响应与官方版一致。
func TestStatic_range_single(t *testing.T) { runRange(t, 6) }

// TestStatic_range_multi 验证 Range 写法 multi 的响应与官方版一致。
func TestStatic_range_multi(t *testing.T) { runRange(t, 7) }

// TestStatic_range_garbage 验证 Range 写法 garbage 的响应与官方版一致。
func TestStatic_range_garbage(t *testing.T) { runRange(t, 8) }

// TestStatic_range_otherUnit 验证 Range 写法 otherUnit 的响应与官方版一致。
func TestStatic_range_otherUnit(t *testing.T) { runRange(t, 9) }

// TestStatic_range_overEnd 验证 Range 写法 overEnd 的响应与官方版一致。
func TestStatic_range_overEnd(t *testing.T) { runRange(t, 10) }

// TestStatic_range_noDash 验证 Range 写法 noDash 的响应与官方版一致。
func TestStatic_range_noDash(t *testing.T) { runRange(t, 11) }

// TestStatic_range_negativeStart 验证 Range 写法 negativeStart 的响应与官方版一致。
func TestStatic_range_negativeStart(t *testing.T) { runRange(t, 12) }

// runRange 对 readme/index.html 发带 Range 的请求。
func runRange(t *testing.T, i int) {
	t.Helper()
	rc := rangeCases[i]
	// 416 的状态文字在保持连接时是标准库的写法，已登记在 docs/deviations.md，所以只比状态码。
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestStatic_range_" + rc.name, IgnoreStatusReason: true})
	getStatic(c, "/readme/index.html", hdr("Range", rc.value))
}

// TestStatic_conditionalIgnored If-Modified-Since、If-None-Match 都被忽略，照常回 200 整个文件。
func TestStatic_conditionalIgnored(t *testing.T) {
	c := staticCase(t, "TestStatic_conditionalIgnored")
	getStatic(c, "/readme/index.html", hdr("If-Modified-Since", "Wed, 01 Jan 2099 00:00:00 GMT"))
	getStatic(c, "/readme/index.html", hdr("If-None-Match", "*"))
}

// TestStatic_head HEAD 不查资源，一律 200 没有内容（官方版 HEAD 的固定行为）。
func TestStatic_head(t *testing.T) {
	c := staticCase(t, "TestStatic_head")
	c.HTTP(harness.Request{Method: "HEAD", Target: "/logo.png", Headers: []harness.Header{hdr("Host", "{{host}}")}})
}

// TestStatic_traversal 路径里的 .. 想跳出根目录：官方版在根目录外一律拒绝。
func TestStatic_traversal(t *testing.T) {
	c := staticCase(t, "TestStatic_traversal")
	getStatic(c, "/../conf/config.ini")
	getStatic(c, "/readme/../../conf/config.ini")
}

// TestStatic_percentDots 编码过的 .. 同样不能跳出根目录。
func TestStatic_percentDots(t *testing.T) {
	c := staticCase(t, "TestStatic_percentDots")
	getStatic(c, "/%2e%2e/conf/config.ini")
	getStatic(c, "/%2E%2E%2fconf/config.ini")
}

// TestStatic_backslash 路径里的反斜杠按 / 处理，防止 Windows 风格路径绕过根目录检查。
func TestStatic_backslash(t *testing.T) {
	c := staticCase(t, "TestStatic_backslash")
	getStatic(c, "/readme\\index.html")
	getStatic(c, "/..\\conf\\config.ini")
}

// TestStatic_queryIgnoredInPath 查询串不参与文件路径。
func TestStatic_queryIgnoredInPath(t *testing.T) {
	getStatic(staticCase(t, "TestStatic_queryIgnoredInPath"), "/readme/index.html?a=1&b=2")
}

// TestStatic_percentPath 路径里的百分号编码按 URLDecodePath 解码后再找文件。
func TestStatic_percentPath(t *testing.T) {
	c := staticCase(t, "TestStatic_percentPath")
	getStatic(c, "/%72eadme/index.html")
	getStatic(c, "/readme/index%2ehtml")
}

// TestStatic_connectionClose 请求带 Connection: close：文件响应也要关连接。
func TestStatic_connectionClose(t *testing.T) {
	getStatic(staticCase(t, "TestStatic_connectionClose"), "/readme/index.html", hdr("Connection", "close"))
}

// TestStatic_virtualPath 虚拟目录：第一段路径是虚拟名时映射到另一个磁盘目录；根目录页里多一项 virtual path。
func TestStatic_virtualPath(t *testing.T) {
	c := staticCase(t, "TestStatic_virtualPath", httpOverlay("virtualPath", "v1,./www/webassist;v2,./www/readme"))
	getStatic(c, "/v1/js/")
	getStatic(c, "/v2/")
	getStatic(c, "/v1/js/utils.js")
	getStatic(c, "/")
}

// TestStatic_virtualBad 虚拟目录指向不存在的路径，或访问虚拟目录里不存在的文件。
func TestStatic_virtualBad(t *testing.T) {
	c := staticCase(t, "TestStatic_virtualBad", httpOverlay("virtualPath", "bad,./www/not_exist;v1,./www/webassist"))
	getStatic(c, "/bad/x.html")
	getStatic(c, "/v1/not_exist.html")
	getStatic(c, "/v1/../logo.png")
}

// TestStatic_rootPath http.rootPath 指向子目录：该目录成为网站根。
func TestStatic_rootPath(t *testing.T) {
	c := staticCase(t, "TestStatic_rootPath", httpOverlay("rootPath", "./www/webassist"))
	getStatic(c, "/index.html")
	getStatic(c, "/js/")
	getStatic(c, "/logo.png")
}

// TestStatic_enableVhost general.enable_vhost=1 时文件路径里多一层 vhost 目录。
func TestStatic_enableVhost(t *testing.T) {
	c := staticCase(t, "TestStatic_enableVhost", harness.ConfigOverlay{Section: "general", Key: "enableVhost", Value: "1"})
	getStatic(c, "/logo.png")
	getStatic(c, "/")
}

// TestStatic_ipDenied allow_ip_range 不包含客户端地址：文件与目录都回 401 和固定文字。
func TestStatic_ipDenied(t *testing.T) {
	c := staticCase(t, "TestStatic_ipDenied", httpOverlay("allow_ip_range", "1.2.3.4"))
	getStatic(c, "/logo.png")
	getStatic(c, "/webassist/js/")
	getStatic(c, "/readme/")
}

// TestStatic_ipAllowed 范围是区间并带空格、空项：命中就放行。
func TestStatic_ipAllowed(t *testing.T) {
	c := staticCase(t, "TestStatic_ipAllowed", httpOverlay("allow_ip_range", " 1.2.3.4 , ,0.0.0.0 - 255.255.255.255,::1"))
	getStatic(c, "/readme/index.html")
}

// TestStatic_ipRangeInvalid 全部范围都写错：等于没有限制。
func TestStatic_ipRangeInvalid(t *testing.T) {
	c := staticCase(t, "TestStatic_ipRangeInvalid", httpOverlay("allow_ip_range", "bad,x-y,1.2.3.4-::1,1-2-3"))
	getStatic(c, "/readme/index.html")
}

// TestStatic_ipv6 范围只写了 IPv6：IPv4 客户端不在范围内（两种地址不互相比较）。
func TestStatic_ipv6(t *testing.T) {
	c := staticCase(t, "TestStatic_ipv6", httpOverlay("allow_ip_range", "::1,fe80::-fe80::ffff"))
	getStatic(c, "/readme/index.html")
}

// TestStatic_forwardedHeader http.forwarded_ip_header 指定的头里的地址代替连接地址参与范围检查。
func TestStatic_forwardedHeader(t *testing.T) {
	c := staticCase(t, "TestStatic_forwardedHeader", httpOverlay("allow_ip_range", "1.2.3.4"), httpOverlay("forwarded_ip_header", "X-Real-IP"))
	getStatic(c, "/readme/index.html", hdr("X-Real-IP", "1.2.3.4"))
	getStatic(c, "/readme/index.html", hdr("X-Real-IP", "5.6.7.8"))
	getStatic(c, "/readme/index.html")
}

// 跨域用例：Origin 在白名单里时回显 Origin 并带 Allow-Credentials、Vary。
func TestStatic_corsEcho(t *testing.T) {
	c := staticCase(t, "TestStatic_corsEcho")
	getStatic(c, "/readme/index.html", hdr("Origin", "http://a.example.com"))
	getStatic(c, "/nothing", hdr("Origin", "http://a.example.com"))
}

// TestStatic_corsList 白名单是逗号分隔的列表，比较不分大小写，两边的空格被去掉。
func TestStatic_corsList(t *testing.T) {
	c := staticCase(t, "TestStatic_corsList", httpOverlay("allow_origins", " http://b.example.com , http://C.example.com "))
	getStatic(c, "/readme/index.html", hdr("Origin", "http://B.EXAMPLE.com"))
	getStatic(c, "/readme/index.html", hdr("Origin", "http://c.example.com"))
	getStatic(c, "/readme/index.html", hdr("Origin", "http://a.example.com"))
}

// TestStatic_corsOff 白名单为空：任何 Origin 都不加跨域头。
func TestStatic_corsOff(t *testing.T) {
	c := staticCase(t, "TestStatic_corsOff", httpOverlay("allow_origins", ""))
	getStatic(c, "/readme/index.html", hdr("Origin", "http://a.example.com"))
}

// TestStatic_preflight OPTIONS 预检：Origin 在白名单时回显请求头列表、方法列表和缓存时间。
func TestStatic_preflight(t *testing.T) {
	c := staticCase(t, "TestStatic_preflight")
	opt := func(h ...harness.Header) {
		c.HTTP(harness.Request{Method: "OPTIONS", Target: "/index/api/version", Headers: append([]harness.Header{hdr("Host", "{{host}}")}, h...)})
	}
	opt(hdr("Origin", "http://a.example.com"), hdr("Access-Control-Request-Method", "POST"), hdr("Access-Control-Request-Headers", "X-A, Content-Type"))
	opt(hdr("Origin", "http://a.example.com"))
	opt()
}

// TestStatic_preflightDenied Origin 不在白名单：只回 Allow，没有任何跨域头。
func TestStatic_preflightDenied(t *testing.T) {
	c := staticCase(t, "TestStatic_preflightDenied", httpOverlay("allow_origins", "http://b.example.com"))
	c.HTTP(harness.Request{Method: "OPTIONS", Target: "/logo.png", Headers: []harness.Header{
		hdr("Host", "{{host}}"), hdr("Origin", "http://a.example.com"), hdr("Access-Control-Request-Headers", "X-A"),
	}})
}

// hookAccessPath 是 on_http_access 的 Hook 路径。
const hookAccessPath = "/index/hook/on_http_access"

// accessHookRules 是 on_http_access 请求里随运行变化的字段规则。
func accessHookRules() []harness.Rule {
	const num = `[0-9]+`
	return []harness.Rule{
		{In: harness.InHeader("Host"), Equals: "{{hook.host}}", Reason: "容器访问宿主 Hook 的主机名与端口"},
		{In: harness.InHeader("Content-Length"), Shape: num, Tag: "content_length", Reason: "体里有随运行变化的地址、端口和会话号，位数不同"},
		{In: harness.InBody, Path: "ip", Shape: `[0-9a-f.:]+`, Tag: "ip", Reason: "容器里看到的是 docker 网关地址，Go 版是 127.0.0.1"},
		{In: harness.InBody, Path: "port", Shape: num, Tag: "port", Reason: "客户端临时端口"},
		{In: harness.InBody, Path: "id", Shape: `[0-9]+-[0-9]+`, Tag: "sockid", Reason: "会话标识由线程号和 fd 组成"},
		{
			In: harness.InBody, Regex: `"header.Cookie" : "ZLM_HTTP_COOKIE=([^"]*)"`, Shape: `[a-zA-Z0-9]*`, Tag: "cookie_in", Optional: true,
			Reason: "请求带的 Cookie 是上一次下发的随机值，或用例故意写的空值、不存在的值（请求头本身在金样里可见）",
		},
		{In: harness.InBody, Regex: `"file_path" : "([^"]*)/www/`, Shape: `/.+`, Tag: "bin_dir", Reason: "官方版在容器里的 /opt/media/bin，Go 版在临时运行目录"},
		{In: harness.InBody, Path: `["header.Host"]`, Equals: "{{host}}", Reason: "请求头里的服务地址"},
	}
}

// accessHookCase 启动带 on_http_access 的服务，Hook 应答固定为 body。
func accessHookCase(t *testing.T, name, body string, overlays ...harness.ConfigOverlay) *harness.Case {
	t.Helper()
	hs := harness.StartHookServer(t)
	hs.SetHandler(hookAccessPath, harness.HookHandler{
		Headers: []harness.Header{{Name: "Content-Type", Value: "application/json"}},
		Body:    []byte(body),
	})
	return harness.NewCase(t, harness.CaseOptions{Name: name, Start: harness.StartOptions{
		Hook: hs, HookNames: []string{"on_http_access"}, ExtraOverlays: overlays,
	}})
}

// cookieOf 取响应 Set-Cookie 头里 ZLM_HTTP_COOKIE 的 name=value 部分，没有就让用例失败。
func cookieOf(t *testing.T, c *harness.Case, resp harness.Response) string {
	t.Helper()
	for _, h := range resp.Headers {
		if strings.EqualFold(h.Name, "Set-Cookie") && strings.HasPrefix(h.Value, "ZLM_HTTP_COOKIE=") {
			pair, _, _ := strings.Cut(h.Value, ";")
			c.SetVar("cookie", pair)
			return pair
		}
	}
	t.Fatalf("响应里没有 ZLM_HTTP_COOKIE: %+v", resp.Headers)
	return ""
}

// accessCookieRules 是 Set-Cookie 里随机值和过期时间的规则。
func accessCookieRules() []harness.Rule {
	return []harness.Rule{
		{
			In: harness.InHeader("Set-Cookie"), Regex: `^ZLM_HTTP_COOKIE=([^;]*);`, Shape: `[a-f0-9]{32}`, Tag: "cookie", Optional: true,
			Reason: "Cookie 值是随机的 32 位小写十六进制",
		},
		{
			In: harness.InHeader("Set-Cookie"), Regex: `;expires=([^;]*);path=`, Shape: harness.HTTPDateShape, Tag: "date", Optional: true,
			Reason: "过期时间是当前时间加有效期，只验证为日期格式",
		},
	}
}

// TestHook_httpAccess_ok 鉴权通过并缓存 60 秒：第一次回调 Hook 并下发 Cookie（路径是文件所在目录），带 Cookie 再访问不再回调。
func TestHook_httpAccess_ok(t *testing.T) {
	c := accessHookCase(t, "TestHook_httpAccess_ok", `{"code":0,"err":"","path":"","second":60}`)
	resp := c.HTTP(harness.Request{Method: "GET", Target: "/readme/index.html", Headers: []harness.Header{hdr("Host", "{{host}}")}}, accessCookieRules()...)
	c.HookWait(hookAccessPath, 1, hookWaitTimeout, accessHookRules()...)
	cookieOf(t, c, resp)
	getStatic(c, "/readme/index.html", hdr("Cookie", "{{cookie}}"))
	getStatic(c, "/webassist/index.html", hdr("Cookie", "{{cookie}}"))
	c.HookWait(hookAccessPath, 2, hookWaitTimeout, accessHookRules()...)
}

// TestHook_httpAccess_dir 目录页鉴权：Cookie 路径是目录自己；缓存期内访问同目录文件不再回调。
func TestHook_httpAccess_dir(t *testing.T) {
	c := accessHookCase(t, "TestHook_httpAccess_dir", `{"code":0,"err":"","path":"","second":60}`)
	resp := c.HTTP(harness.Request{Method: "GET", Target: "/webassist/js/", Headers: []harness.Header{hdr("Host", "{{host}}")}}, accessCookieRules()...)
	c.HookWait(hookAccessPath, 1, hookWaitTimeout, accessHookRules()...)
	cookieOf(t, c, resp)
	getStatic(c, "/webassist/js/utils.js", hdr("Cookie", "{{cookie}}"))
	getStatic(c, "/webassist/js", hdr("Cookie", "{{cookie}}"))
}

// TestHook_httpAccess_deny 鉴权失败并缓存：回 401，正文是 err；缓存期内同一目录同样的请求直接回同一个错误，不再回调。
func TestHook_httpAccess_deny(t *testing.T) {
	c := accessHookCase(t, "TestHook_httpAccess_deny", `{"code":0,"err":"not for you","path":"","second":60}`)
	resp := c.HTTP(harness.Request{Method: "GET", Target: "/readme/index.html", Headers: []harness.Header{hdr("Host", "{{host}}")}}, accessCookieRules()...)
	c.HookWait(hookAccessPath, 1, hookWaitTimeout, accessHookRules()...)
	cookieOf(t, c, resp)
	getStatic(c, "/readme/index.html", hdr("Cookie", "{{cookie}}"))
	getStatic(c, "/readme/", hdr("Cookie", "{{cookie}}"))
}

// TestHook_httpAccess_second0 second 为 0 时结果不缓存：不下发 Cookie，每次请求都回调。
func TestHook_httpAccess_second0(t *testing.T) {
	c := accessHookCase(t, "TestHook_httpAccess_second0", `{"code":0,"err":"","path":"","second":0}`)
	getStatic(c, "/readme/index.html")
	getStatic(c, "/readme/index.html")
	c.HookWait(hookAccessPath, 2, hookWaitTimeout, accessHookRules()...)
}

// TestHook_httpAccess_pathScope Hook 指定授权目录：Cookie 只对该目录生效；没有结尾 / 的前缀不会命中同前缀的兄弟目录。
func TestHook_httpAccess_pathScope(t *testing.T) {
	c := accessHookCase(t, "TestHook_httpAccess_pathScope", `{"code":0,"err":"","path":"/web","second":60}`)
	resp := c.HTTP(harness.Request{Method: "GET", Target: "/webassist/index.html", Headers: []harness.Header{hdr("Host", "{{host}}")}}, accessCookieRules()...)
	c.HookWait(hookAccessPath, 1, hookWaitTimeout, accessHookRules()...)
	cookieOf(t, c, resp)
	getStatic(c, "/webassist/index.html", hdr("Cookie", "{{cookie}}"))
	c.HookWait(hookAccessPath, 2, hookWaitTimeout, accessHookRules()...)
}

// TestHook_httpAccess_pathSlash Hook 指定的授权目录以 / 结尾：目录下及子目录的请求命中 Cookie，路径恰好等于该目录也命中。
func TestHook_httpAccess_pathSlash(t *testing.T) {
	c := accessHookCase(t, "TestHook_httpAccess_pathSlash", `{"code":0,"err":"","path":"/webassist/","second":60}`)
	resp := c.HTTP(harness.Request{Method: "GET", Target: "/webassist/index.html", Headers: []harness.Header{hdr("Host", "{{host}}")}}, accessCookieRules()...)
	c.HookWait(hookAccessPath, 1, hookWaitTimeout, accessHookRules()...)
	cookieOf(t, c, resp)
	getStatic(c, "/webassist/js/utils.js", hdr("Cookie", "{{cookie}}"))
	getStatic(c, "/webassist/", hdr("Cookie", "{{cookie}}"))
	getStatic(c, "/readme/index.html", hdr("Cookie", "{{cookie}}"))
	c.HookWait(hookAccessPath, 2, hookWaitTimeout, accessHookRules()...)
}

// TestHook_httpAccess_cookieBounds Cookie 头里的各种写法：值为空、名字只有前缀、值不存在、多个 Cookie。
func TestHook_httpAccess_cookieBounds(t *testing.T) {
	c := accessHookCase(t, "TestHook_httpAccess_cookieBounds", `{"code":0,"err":"","path":"","second":60}`)
	resp := c.HTTP(harness.Request{Method: "GET", Target: "/readme/index.html", Headers: []harness.Header{hdr("Host", "{{host}}")}}, accessCookieRules()...)
	cookie := cookieOf(t, c, resp)
	for _, v := range []string{"ZLM_HTTP_COOKIE=", "ZLM_HTTP_COOKIE=notexist"} {
		c.HTTP(harness.Request{Method: "GET", Target: "/readme/index.html", Headers: []harness.Header{hdr("Host", "{{host}}"), hdr("Cookie", v)}}, accessCookieRules()...)
	}
	// 下面两种写法里带的是随机 Cookie 值，不进金样，只检查回 200；官方版按子串找 Cookie 名，所以前缀多一个字母也认。
	conn := c.DialHTTP()
	for _, v := range []string{"a=b; " + cookie + "; c=d", "X" + cookie} {
		r := c.HTTPOnUnrecorded(conn, harness.Request{Method: "GET", Target: "/readme/index.html", Headers: []harness.Header{hdr("Host", "{{host}}"), hdr("Cookie", v)}})
		if r.Status != 200 {
			c.Fatalf("Cookie %q 应当放行，实际状态 %d", v, r.Status)
		}
	}
	c.HookWait(hookAccessPath, 3, hookWaitTimeout, accessHookRules()...)
}

// TestHook_httpAccess_uidParams 客户端不带 Cookie 但带相同的查询串：按查询串找到上次的 Cookie 并刷新，不再回调；查询串变了就重新鉴权。
func TestHook_httpAccess_uidParams(t *testing.T) {
	c := accessHookCase(t, "TestHook_httpAccess_uidParams", `{"code":0,"err":"","path":"","second":60}`)
	getStatic(c, "/readme/index.html?token=abc")
	getStatic(c, "/readme/index.html?token=abc")
	getStatic(c, "/readme/index.html?token=xyz")
	c.HookWait(hookAccessPath, 2, hookWaitTimeout, accessHookRules()...)
}

// TestHook_httpAccess_hookFail Hook 接口返回非 200：本次没有访问权限，回 401 和失败原因，不缓存。
func TestHook_httpAccess_hookFail(t *testing.T) {
	hs := harness.StartHookServer(t)
	hs.SetHandler(hookAccessPath, harness.HookHandler{StatusCode: 500, Headers: []harness.Header{{Name: "Content-Length", Value: "0"}}})
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestHook_httpAccess_hookFail", Start: harness.StartOptions{Hook: hs, HookNames: []string{"on_http_access"}}})
	getStatic(c, "/readme/index.html")
}

// TestHook_httpAccess_codeNotZero Hook 返回的 code 不是 0：同样算失败。
func TestHook_httpAccess_codeNotZero(t *testing.T) {
	c := accessHookCase(t, "TestHook_httpAccess_codeNotZero", `{"code":-1,"msg":"nope"}`)
	getStatic(c, "/readme/index.html")
}
