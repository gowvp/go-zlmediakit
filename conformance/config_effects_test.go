package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestConfigEffectsHTTP 用旧连接和新连接分别访问真实入口，防止接口只保存新值却仍使用旧密钥或旧页面。
// 密钥仅用于本地一次性测试实例，不允许改动外部服务。
// 允许略超 40 行，把密钥轮换和两个连接的完整请求顺序留在一起。
func TestConfigEffectsHTTP(t *testing.T) {
	const (
		key        = "api.secret"
		body       = "http.notFound"
		charset    = "http.charSet"
		origin     = "http.allow_origins"
		block      = "beta&" + charset + "=gb2312&" + origin + "="
		restore    = "alpha&" + charset + "=utf-8&" + origin + "=*"
		rotate     = "/index/api/setServerConfig?secret={{secret}}&" + key + "=rotated-test-only"
		newVersion = "/index/api/version?secret=rotated-test-only"
		revert     = "/index/api/setServerConfig?secret=rotated-test-only&" + key + "={{secret}}"
	)
	c := harness.NewCase(t, harness.CaseOptions{
		Name: t.Name(), NeedsLocal: true, Mutates: "热改鉴权密钥和静态资源响应，再反向切回",
		Start: harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{httpOverlay("notFound", "alpha")}},
	})
	conn := c.DialHTTP()
	c.HTTPOn(conn, ipRequest("GET", ipVersionSecret, nil), ipRules()...)
	ipGet(c, ipVersionNone)
	ipGet(c, ipVersionWrong)
	ipGet(c, rotate)
	c.HTTPOn(conn, ipRequest("GET", ipVersionSecret, nil), ipRules()...)
	ipGet(c, ipVersionSecret)
	// 官方拒绝旧密钥后会主动断开连接。反向切换另建一条已通过新密钥鉴权的连接。
	conn = c.DialHTTP()
	c.HTTPOn(conn, ipRequest("GET", newVersion, nil), ipRules()...)
	ipGet(c, revert)
	c.HTTPOn(conn, ipRequest("GET", ipVersionSecret, nil), ipRules()...)
	ipGet(c, newVersion)
	missing := ipRequest("GET", "/missing117.html", nil, hdr("Origin", "https://site.example"))
	c.HTTPOn(conn, missing, accessCookieRules()...)
	// 一次改三个能独立观察的字段，重复设置后再切回，分别比较正文、字符集和跨域头。
	for _, values := range []string{block, block, restore} {
		ipGet(c, "/index/api/setServerConfig?secret={{secret}}&"+body+"="+values)
		c.HTTPOn(conn, missing, accessCookieRules()...)
		c.HTTP(missing, accessCookieRules()...)
	}
}
