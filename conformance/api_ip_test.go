package conformance

import (
	"crypto/md5" //nolint:gosec // 登录摘要是官方版规定的 MD5
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// 接口 IP 访问控制（http.allow_ip_range 作用在 HTTP 接口上的那一半）的黑盒用例。
// 官方版的 check_secret 第一步就按「连接对端地址」判断是否在范围内，不在范围回 -100 和固定文字，
// 先于 Cookie、secret 和参数校验；login、logout、webrtc、whip、whep 不调 check_secret，所以不受限制。
// 注意：接口的处理函数在下一轮事件循环里才执行，此时请求头已被清掉，所以 http.forwarded_ip_header
// 对接口不起作用（对文件访问起作用，见 static_test.go 里的 TestStatic_forwardedHeader）。
// 因此用例里「在范围内」固定写成覆盖全部 IPv4 的 ipWideRange，「不在范围内」固定写成 ipOutRange，
// 都不依赖官方版容器和本机各自看到的客户端地址；需要同一台服务先放行再拦截时，用 setServerConfig 在线改范围。

const (
	// ipOutRange 是一定不包含测试客户端地址的范围，用来制造「被拦」。
	ipOutRange = "1.2.3.4"
	// ipWideRange 覆盖全部 IPv4 地址，用来制造「放行」。
	ipWideRange = "0.0.0.0-255.255.255.255"
	// ipForwardHeader 是用例里配成 http.forwarded_ip_header 的头名，用来证明它对接口不起作用。
	ipForwardHeader = "X-Real-IP"
	// ipVersionSecret、ipVersionNone、ipVersionWrong 是常用的请求目标：version 只读、没有随机字段，
	// 适合当放行时的正常响应；三种写法分别是正确 secret、不带 secret、错误 secret。
	ipVersionSecret = "/index/api/version?secret={{secret}}"
	ipVersionNone   = "/index/api/version"
	ipVersionWrong  = "/index/api/version?secret=invalid-secret"
	// ipForwardHeaderCanon 是 Go 规范化后的转发头名：Hook 请求体里 header.<名字> 的名字，官方版原样保留客户端写法，
	// Go 版按标准库规范化（已登记的差异，见 docs/deviations.md），所以回调用例只用规范化后的写法发请求，两边金样一致。
	ipForwardHeaderCanon = "X-Real-Ip"
	// ipHookForwardedValue 是 downloadFile 回调用例里放在转发头里的假地址，回调体里的 ip 不能是它。
	ipHookForwardedValue = "9.9.9.9"
	// ipSetRangePrefix 是在线改 http.allow_ip_range 的请求目标前缀，后面接新的范围。
	ipSetRangePrefix = "/index/api/setServerConfig?secret={{secret}}&http.allow_ip_range="
	// ipDeniedMsg 是不在范围时响应体里的错误文字，并发用例按它断言。
	ipDeniedMsg = "Your ip is not allowed to access the service."
	// ipConcurrentWorkers 和 ipConcurrentRounds 是并发用例的连接数和每个连接发的请求数。
	ipConcurrentWorkers = 12
	ipConcurrentRounds  = 6
	// ipHTTPTimeout 是用例自己发请求（并发、HTTPS）时的超时。
	ipHTTPTimeout = 15 * time.Second
	// ipNoSuchFileArg 是 downloadFile 用例统一请求的文件参数：路径在 api.downloadRoot（设成 /）之下但文件不存在，
	// 放行时回 404、被拦时回 401，避免官方版容器和本机的文件内容不同。
	ipNoSuchFileArg = "file_path=%2Fzlm-conformance-no-such-file"
	// loginDigestPrefix 是登录摘要的固定前缀：MD5("zlmediakit:" + secret + ":" + 登录前 Cookie 值)。
	loginDigestPrefix = "zlmediakit:"
)

// ipOverlays 返回 http 章节的覆盖项：ranges 是 allow_ip_range 的原文；
// forwarded 为真时再把 forwarded_ip_header 配成 ipForwardHeader。
func ipOverlays(ranges string, forwarded bool) []harness.ConfigOverlay {
	overlays := []harness.ConfigOverlay{httpOverlay("allow_ip_range", ranges)}
	if forwarded {
		overlays = append(overlays, httpOverlay("forwarded_ip_header", ipForwardHeader))
	}
	return overlays
}

// apiIPCase 启动一台设置了 http.allow_ip_range 的服务（forwarded 见 ipOverlays），name 是金样文件名。
func apiIPCase(t *testing.T, name, ranges string, forwarded bool) *harness.Case {
	t.Helper()
	return staticCase(t, name, ipOverlays(ranges, forwarded)...)
}

// apiIPMutCase 和 apiIPCase 一样，但用例里会用 setServerConfig 改服务的 http.allow_ip_range，
// 所以要声明会改动服务状态；服务每个用例单独启动，用例结束后随服务一起销毁，不需要改回。
func apiIPMutCase(t *testing.T, name, ranges string, extra ...harness.ConfigOverlay) *harness.Case {
	t.Helper()
	return harness.NewCase(t, harness.CaseOptions{
		Name:    name,
		Mutates: "setServerConfig 把 http.allow_ip_range 改成 " + ipOutRange + "（服务随用例销毁）",
		Start:   harness.StartOptions{ExtraOverlays: append(ipOverlays(ranges, false), extra...)},
	})
}

// ipRequest 构造一条带 Host 头的请求；extra 是额外的请求头，body 为空表示没有请求体。
func ipRequest(method, target string, body []byte, extra ...harness.Header) harness.Request {
	headers := append([]harness.Header{hdr("Host", "{{host}}")}, extra...)
	return harness.Request{Method: method, Target: target, Headers: headers, Body: body}
}

// ipHeaderRules 是响应头里随机 Cookie 的规则：未登录访问时头里有随机的登录前 Cookie，
// 登录成功的响应带登录后 Cookie，被 IP 拦下或走登录之外的流程时没有，所以都允许不命中；
// 命中时值只验证形状，其余文字照常逐字比对。
func ipHeaderRules() []harness.Rule {
	rules := optionalRules(apiCommonRules())
	return append(rules, harness.Rule{
		In: harness.InHeader("Set-Cookie"), Regex: `^ZLM_LOGINED=([^;]*);`, Shape: `[a-f0-9]{32}`, Tag: "logined", Optional: true,
		Reason: "登录成功时下发的登录后 Cookie 值是随机的 32 位小写十六进制",
	})
}

// ipRules 在 ipHeaderRules 之外加上响应体里随机 cookie 字段的规则（-100 的响应体里带一份登录前 Cookie 值），
// 只用于响应体是 JSON 对象的接口。
func ipRules() []harness.Rule {
	return append(ipHeaderRules(), optionalRules(wrongSecretRules())...)
}

// ipGet 发一条 GET 请求并记录观测；extra 是额外的请求头。
func ipGet(c *harness.Case, target string, extra ...harness.Header) harness.Response {
	return c.HTTP(ipRequest("GET", target, nil, extra...), ipRules()...)
}

// ipPost 发一条 POST 请求（表单或 JSON 由 contentType 决定）并记录观测。
func ipPost(c *harness.Case, target, contentType, body string) harness.Response {
	return c.HTTP(ipRequest("POST", target, []byte(body), hdr("Content-Type", contentType)), ipRules()...)
}

// cookiePair 取响应 Set-Cookie 里指定名字的「名字=值」部分（不含属性）；响应里没有就终止用例。
func cookiePair(c *harness.Case, resp harness.Response, name string) string {
	for _, h := range resp.Headers {
		if strings.EqualFold(h.Name, "Set-Cookie") && strings.HasPrefix(h.Value, name+"=") {
			return strings.SplitN(h.Value, ";", 2)[0]
		}
	}
	c.Fatalf("响应里没有 Set-Cookie %s=…: %+v", name, resp.Headers)
	return ""
}

// loginDigest 按官方版的规则算登录摘要：pair 是登录前 Cookie 的「名字=值」，摘要里只用值。
func loginDigest(secret, pair string) string {
	_, value, _ := strings.Cut(pair, "=")
	sum := md5.Sum([]byte(loginDigestPrefix + secret + ":" + value)) //nolint:gosec // 与官方版保持一致
	return hex.EncodeToString(sum[:])
}

// TestAPI_ipDenied 客户端地址不在范围内：不管带正确、错误还是没有 secret，也不管带什么 Cookie 或用 POST，
// 都先被 IP 拦下，回 -100 和固定文字，不下发 Cookie；同一请求重复发结果不变。
func TestAPI_ipDenied(t *testing.T) {
	c := apiIPCase(t, "TestAPI_ipDenied", ipOutRange, false)
	ipGet(c, ipVersionSecret)
	ipGet(c, ipVersionNone)
	ipGet(c, ipVersionWrong)
	ipGet(c, ipVersionSecret)
	ipGet(c, ipVersionSecret, hdr("Cookie", "ZLM_LOGINED=abc"))
	ipGet(c, ipVersionNone, hdr("Cookie", "ZLM_UNLOGIN=abc"))
	ipPost(c, "/index/api/version", "application/x-www-form-urlencoded", "secret={{secret}}")
	ipPost(c, "/index/api/version", "application/json", `{"secret":"{{secret}}"}`)
}

// TestAPI_ipDeniedOrder IP 校验先于参数校验，也先于接口的处理：缺必填参数的请求报 IP 错而不是 -300；
// 想靠 setServerConfig 自己把范围放开的请求不会执行，下一个请求仍然被拦。
func TestAPI_ipDeniedOrder(t *testing.T) {
	c := apiIPCase(t, "TestAPI_ipDeniedOrder", ipOutRange, false)
	ipGet(c, "/index/api/getMediaInfo?secret={{secret}}")
	ipGet(c, "/index/api/close_streams?secret={{secret}}&schema=rtsp&force=1")
	ipGet(c, ipSetRangePrefix+ipWideRange)
	ipGet(c, ipVersionSecret)
}

// TestAPI_ipReload 运行中用 setServerConfig 改 http.allow_ip_range，下一个请求立刻按新范围判断：
// 放行时缺必填参数报 -300；范围改成不包含客户端后，同一个请求（含缺参数的、再次想放开范围的）一律先报 IP 错。
func TestAPI_ipReload(t *testing.T) {
	c := apiIPMutCase(t, "TestAPI_ipReload", ipWideRange)
	ipGet(c, ipVersionSecret)
	ipGet(c, "/index/api/getMediaInfo?secret={{secret}}")
	ipGet(c, ipSetRangePrefix+ipOutRange)
	ipGet(c, ipVersionSecret)
	ipGet(c, "/index/api/getMediaInfo?secret={{secret}}")
	ipGet(c, ipSetRangePrefix+ipWideRange)
}

// TestAPI_ipLoginFlow 登录后 Cookie 不能绕过 IP：范围放开时登录拿到登录后 Cookie 并能凭它免 secret 访问；
// 把范围改成不包含客户端后，带着它也被拦；login、logout 不受限制，被拦状态下仍能登录，但新拿到的 Cookie 同样过不了 IP。
func TestAPI_ipLoginFlow(t *testing.T) {
	c := apiIPMutCase(t, "TestAPI_ipLoginFlow", ipWideRange)
	secret := c.Server().Secret()
	unlogin := cookiePair(c, ipGet(c, ipVersionNone), "ZLM_UNLOGIN")
	c.SetVar("unlogin", unlogin)
	c.SetVar("digest", loginDigest(secret, unlogin))
	c.SetVar("logined", cookiePair(c, ipGet(c, "/index/api/login?digest={{digest}}", hdr("Cookie", "{{unlogin}}")), "ZLM_LOGINED"))
	ipGet(c, ipVersionNone, hdr("Cookie", "{{logined}}"))
	ipGet(c, "/index/api/setServerConfig?http.allow_ip_range="+ipOutRange, hdr("Cookie", "{{logined}}"))
	ipGet(c, ipVersionNone, hdr("Cookie", "{{logined}}"))
	ipGet(c, ipVersionSecret, hdr("Cookie", "{{logined}}"))
	unlogin2 := cookiePair(c, ipGet(c, "/index/api/logout"), "ZLM_UNLOGIN")
	c.SetVar("unlogin2", unlogin2)
	c.SetVar("digest2", loginDigest(secret, unlogin2))
	c.SetVar("logined2", cookiePair(c, ipGet(c, "/index/api/login?digest={{digest2}}", hdr("Cookie", "{{unlogin2}}")), "ZLM_LOGINED"))
	ipGet(c, ipVersionNone, hdr("Cookie", "{{logined2}}"))
}

// TestAPI_ipAllowed 范围写得很宽并带空格、空项：在范围内放行，但通过 IP 不等于免密，
// 不带 secret 和错误 secret 仍按鉴权失败处理。
func TestAPI_ipAllowed(t *testing.T) {
	c := apiIPCase(t, "TestAPI_ipAllowed", " 1.2.3.4 , ,0.0.0.0 - 255.255.255.255,::1", false)
	ipGet(c, ipVersionSecret)
	ipGet(c, ipVersionNone)
	ipGet(c, ipVersionWrong)
}

// TestAPI_ipRangeInvalid 范围里全是写错的项：等于没有限制，鉴权照常。
func TestAPI_ipRangeInvalid(t *testing.T) {
	c := apiIPCase(t, "TestAPI_ipRangeInvalid", "bad,x-y,1.2.3.4-::1,1-2-3", false)
	ipGet(c, ipVersionSecret)
	ipGet(c, ipVersionNone)
}

// TestAPI_ipEmpty 范围配成空串：不限制。
func TestAPI_ipEmpty(t *testing.T) {
	c := apiIPCase(t, "TestAPI_ipEmpty", "", false)
	ipGet(c, ipVersionSecret)
	ipGet(c, ipVersionNone)
}

// TestAPI_ipOnlySeparators 范围里只有逗号和空白：没有任何有效项，同样不限制。
func TestAPI_ipOnlySeparators(t *testing.T) {
	c := apiIPCase(t, "TestAPI_ipOnlySeparators", " , ,, ", false)
	ipGet(c, ipVersionSecret)
	ipGet(c, ipVersionNone)
}

// TestAPI_ipv6Range 范围只写了 IPv6：客户端用 IPv4 连接，两种地址不互相比较，被拦。
func TestAPI_ipv6Range(t *testing.T) {
	c := apiIPCase(t, "TestAPI_ipv6Range", "::1,fe80::-fe80::ffff", false)
	ipGet(c, ipVersionSecret)
	ipGet(c, ipVersionNone)
}

// TestAPI_ipForwardedIgnored 配了转发头也不影响接口：范围是 1.2.3.4 时，头里写范围内的地址、不带头、头为空、
// 头名换小写、同名头出现两次，客户端地址都还是连接地址，一律被拦。
func TestAPI_ipForwardedIgnored(t *testing.T) {
	c := apiIPCase(t, "TestAPI_ipForwardedIgnored", ipOutRange, true)
	ipGet(c, ipVersionSecret, hdr(ipForwardHeader, ipOutRange))
	ipGet(c, ipVersionSecret)
	ipGet(c, ipVersionSecret, hdr(ipForwardHeader, ""))
	ipGet(c, ipVersionSecret, hdr("x-real-ip", ipOutRange))
	ipGet(c, ipVersionSecret, hdr(ipForwardHeader, "5.6.7.8"), hdr(ipForwardHeader, ipOutRange))
}

// TestAPI_ipForwardedIgnoredAllowed 反过来，范围覆盖全部 IPv4 时，头里写不是地址的字符串、IPv6 地址（两者若被当成客户端地址都会被拦）
// 和普通的 IPv4 地址都照常放行：转发头的内容既不能放开、也不能拦住接口。
func TestAPI_ipForwardedIgnoredAllowed(t *testing.T) {
	c := apiIPCase(t, "TestAPI_ipForwardedIgnoredAllowed", ipWideRange, true)
	ipGet(c, ipVersionSecret)
	ipGet(c, ipVersionSecret, hdr(ipForwardHeader, "abc"))
	ipGet(c, ipVersionSecret, hdr(ipForwardHeader, "::1"))
	ipGet(c, ipVersionSecret, hdr(ipForwardHeader, ipOutRange))
}

// TestAPI_ipExempt 不调 check_secret 的 login、logout 不受 IP 范围限制：同一个客户端调普通接口被拦，调它们照常工作；
// getApiList 和它的别名 /index/ 共用一个处理函数，里面会做 check_secret，所以同样被拦。
func TestAPI_ipExempt(t *testing.T) {
	c := apiIPCase(t, "TestAPI_ipExempt", ipOutRange, false)
	ipGet(c, ipVersionSecret)
	ipGet(c, "/index/api/getApiList")
	ipGet(c, "/index/")
	ipGet(c, "/index/api/login")
	ipGet(c, "/index/api/login?digest=wrong")
	ipGet(c, "/index/api/logout")
}

// ipVersionCode 通过标准库客户端向 base 发一次 version 请求，返回响应体里的 code 和 msg；
// 并发用例用它，不进金样，两边各自断言。
func ipVersionCode(client *http.Client, base, secret string) (code int, msg string, err error) {
	resp, err := client.Get(base + "/index/api/version?secret=" + secret)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close() // 尽力清理：响应体读完后的关闭失败不影响结果
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, "", err
	}
	var body struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return 0, "", fmt.Errorf("响应不是 JSON: %q: %w", data, err)
	}
	return body.Code, body.Msg, nil
}

// ipHammer 用 ipConcurrentWorkers 个客户端同时各发 ipConcurrentRounds 次 version 请求，要求每个响应都是 wantCode 和 wantMsg；
// keepAlive 为真时所有客户端共用一个复用连接的客户端，否则每个请求新建连接。
func ipHammer(c *harness.Case, keepAlive bool, wantCode int, wantMsg string) {
	client := &http.Client{Timeout: ipHTTPTimeout, Transport: &http.Transport{DisableKeepAlives: !keepAlive}}
	defer client.CloseIdleConnections()
	base, secret := c.Server().HTTPBaseURL(), c.Server().Secret()
	errs := make(chan error, ipConcurrentWorkers*ipConcurrentRounds)
	var wg sync.WaitGroup
	for worker := range ipConcurrentWorkers {
		wg.Go(func() {
			for round := range ipConcurrentRounds {
				code, msg, err := ipVersionCode(client, base, secret)
				if err != nil {
					errs <- fmt.Errorf("客户端 %d 第 %d 次: %w", worker, round, err)
				} else if code != wantCode || msg != wantMsg {
					errs <- fmt.Errorf("客户端 %d 第 %d 次: code=%d msg=%q，应为 code=%d msg=%q", worker, round, code, msg, wantCode, wantMsg)
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		c.Fatalf("并发请求结果不对: %v", err)
	}
}

// TestAPI_ipConcurrent 多个连接同时请求：范围放开时每个请求都放行（共用连接和每次新连接各一轮），
// 在线改成不包含客户端的范围后，下一批并发请求每个都被拦，结果不串。
// 并发部分不进金样，两边各自断言；中间的 setServerConfig 和前后各一条普通请求进金样。
func TestAPI_ipConcurrent(t *testing.T) {
	c := apiIPMutCase(t, "TestAPI_ipConcurrent", ipWideRange)
	ipGet(c, ipVersionSecret)
	ipHammer(c, true, 0, "")
	ipHammer(c, false, 0, "")
	ipGet(c, ipSetRangePrefix+ipOutRange)
	ipGet(c, ipVersionSecret)
	ipHammer(c, true, -100, ipDeniedMsg)
	ipHammer(c, false, -100, ipDeniedMsg)
}

// ipHTTPSResult 是 HTTPS 用例里一次请求的结果：只记状态码和体，不记随时间变化的头。
type ipHTTPSResult struct {
	Name   string `json:"name"`
	Status int    `json:"status"`
	Body   string `json:"body"`
}

// ipHTTPSGet 通过 HTTPS 端口发一条 GET 请求；服务用自带的自签名证书，所以不校验证书。
func ipHTTPSGet(srv harness.Server, name, target string) (ipHTTPSResult, error) {
	client := &http.Client{Timeout: ipHTTPTimeout, Transport: &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // 官方版自带自签名证书
	}}
	resp, err := client.Get("https://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(srv.Ports().HTTPS)) + target)
	if err != nil {
		return ipHTTPSResult{}, fmt.Errorf("%s: %w", name, err)
	}
	defer resp.Body.Close() // 尽力清理：响应体读完后的关闭失败不影响结果
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return ipHTTPSResult{}, fmt.Errorf("%s: %w", name, err)
	}
	return ipHTTPSResult{Name: name, Status: resp.StatusCode, Body: string(body)}, nil
}

// TestAPI_ipHTTPS HTTPS 端口和明文端口行为一致：范围放开时放行，通过 HTTPS 在线改成不包含客户端的范围后被拦。
func TestAPI_ipHTTPS(t *testing.T) {
	c := apiIPMutCase(t, "TestAPI_ipHTTPS", ipWideRange)
	c.Doc("HTTPS 接口 IP 范围", func(srv harness.Server) (any, error) {
		secret := "?secret=" + srv.Secret()
		var results []ipHTTPSResult
		for _, step := range []struct{ name, target string }{
			{"范围放开", "/index/api/version" + secret},
			{"在线改范围", "/index/api/setServerConfig" + secret + "&http.allow_ip_range=" + ipOutRange},
			{"范围外", "/index/api/version" + secret},
		} {
			r, err := ipHTTPSGet(srv, step.name, step.target)
			if err != nil {
				return nil, err
			}
			results = append(results, r)
		}
		return results, nil
	})
}

// ipDownloadRoot 返回把 api.downloadRoot 设成 / 的覆盖项，让 downloadFile 的路径检查先通过，之后才轮到 IP 和鉴权。
func ipDownloadRoot() harness.ConfigOverlay {
	return harness.ConfigOverlay{Section: "api", Key: "downloadRoot", Value: "/"}
}

// ipDownloadGet 发一条 downloadFile 的 GET 请求并记录观测：withSecret 为真时带有效 secret，否则只带一个无关参数；
// extra 是额外的请求头。响应是 404 或 401 的纯文本，所以只用响应头规则。
func ipDownloadGet(c *harness.Case, withSecret bool, extra ...harness.Header) harness.Response {
	target := "/index/api/downloadFile?x=1&" + ipNoSuchFileArg
	if withSecret {
		target = "/index/api/downloadFile?secret={{secret}}&" + ipNoSuchFileArg
	}
	return c.HTTP(ipRequest("GET", target, nil, extra...), ipHeaderRules()...)
}

// TestAPI_ipDownloadFile downloadFile 在 secret 校验没通过时回落到文件访问判断，默认只按 IP 范围放行：
// 范围放开时请求一个不存在的文件，范围改成不包含客户端后，不管带不带 secret 都回 401 和固定文字
// （api.downloadRoot 设成 / 让路径检查先通过；用不存在的文件，避免官方版容器和本机的文件内容不同）。
func TestAPI_ipDownloadFile(t *testing.T) {
	c := apiIPMutCase(t, "TestAPI_ipDownloadFile", ipWideRange, ipDownloadRoot())
	ipDownloadGet(c, true)
	ipGet(c, ipSetRangePrefix+ipOutRange)
	ipDownloadGet(c, true)
	ipDownloadGet(c, false)
}

// TestAPI_ipDownloadFileForwarded downloadFile 没开 Hook 时由默认监听者按 IP 范围放行，它取的也是连接地址，不看 http.forwarded_ip_header：
// 范围放开时，头里写不是地址的字符串或 IPv6 地址（两者若被当成客户端地址都会被拦），带不带 secret 都照常放行（文件不存在回 404）；
// 在线改成不包含客户端的范围后，头里写范围内的地址，带不带 secret 都回 401，转发头既放不开也拦不住。
func TestAPI_ipDownloadFileForwarded(t *testing.T) {
	c := apiIPMutCase(t, "TestAPI_ipDownloadFileForwarded", ipWideRange, httpOverlay("forwarded_ip_header", ipForwardHeader), ipDownloadRoot())
	ipDownloadGet(c, true, hdr(ipForwardHeader, "abc"))
	ipDownloadGet(c, false, hdr(ipForwardHeader, "abc"))
	ipDownloadGet(c, false, hdr(ipForwardHeader, "::1"))
	ipGet(c, ipSetRangePrefix+ipOutRange)
	ipDownloadGet(c, true, hdr(ipForwardHeader, ipOutRange))
	ipDownloadGet(c, false, hdr(ipForwardHeader, ipOutRange))
}

// TestAPI_ipDownloadFileHook downloadFile 的 secret 没通过时把请求交给 on_http_access 的监听者，
// 回调体里的 ip 是连接地址，不会被 http.forwarded_ip_header 改写（接口在下一轮事件循环里执行，此时请求头已被清掉）；
// 回调体里其余字段照常逐字比对。官方版容器和本机看到的连接地址不同，所以只断言它不是转发头里的假地址。
func TestAPI_ipDownloadFileHook(t *testing.T) {
	c := accessHookCase(t, "TestAPI_ipDownloadFileHook", `{"code":0,"err":"","path":"","second":0}`,
		httpOverlay("forwarded_ip_header", ipForwardHeaderCanon), ipDownloadRoot())
	c.HTTP(ipRequest("GET", "/index/api/downloadFile?"+ipNoSuchFileArg, nil, hdr(ipForwardHeaderCanon, ipHookForwardedValue)), ipHeaderRules()...)
	rules := slices.DeleteFunc(accessHookRules(), func(r harness.Rule) bool { return r.Tag == "bin_dir" })
	calls := c.HookWait(hookAccessPath, 1, hookWaitTimeout, rules...)
	var body struct {
		IP string `json:"ip"`
	}
	if err := json.Unmarshal(calls[0].Body, &body); err != nil {
		c.Fatalf("Hook 请求体不是 JSON: %q: %v", calls[0].Body, err)
	}
	if body.IP == "" || body.IP == ipHookForwardedValue {
		c.Fatalf("Hook 请求体里的 ip 应该是连接地址，实际是 %q", body.IP)
	}
}
