package webapi

import (
	"crypto/md5" //nolint:gosec // 官方版登录摘要就是 MD5，必须一致
	"encoding/hex"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/httpcookie"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
)

const (
	// cookiePath 是登录相关 Cookie 的 path。
	cookiePath = "/"

	// unloginCookie 和 loginedCookie 是登录前、登录后的 Cookie 名。
	unloginCookie = "ZLM_UNLOGIN"
	loginedCookie = "ZLM_LOGINED"

	// unloginCookieLife 和 loginedCookieLife 是两种 Cookie 的有效期。
	unloginCookieLife = 60 * time.Second
	loginedCookieLife = 24 * time.Hour

	// digestPrefix 是登录摘要的固定前缀：MD5("zlmediakit:" + 密钥 + ":" + 登录前 Cookie 值)。
	digestPrefix = "zlmediakit:"

	msgLoginFirst      = "Please login first"
	msgIPNotAllowed    = "Your ip is not allowed to access the service."
	msgDigestMismatch  = "Digest does not match, incorrect secret?"
	msgNotLogined      = "You are not logined"
	headerSetCookie    = "Set-Cookie"
	headerCookie       = "Cookie"
	secretArgName      = "secret"
	digestArgName      = "digest"
	digestArgRequireTx = `"digest"`
)

// checkSecret 对应官方版 check_secret：依次检查客户端 IP、登录 Cookie、secret 参数。
// IP 按连接地址判断，不看 http.forwarded_ip_header（官方版接口在下一轮事件循环里才执行，请求头已被清掉）。
// 官方版没有「本机免密」规则，这里也没有。通过时返回 nil；没通过返回 -100，
// 此时如果请求里没带登录前 Cookie 会新发一个，随响应的 Set-Cookie 头和体里的 cookie 字段一起返回。
func (c *call) checkSecret() error {
	snap := c.api.cfg.Snapshot()
	if !c.api.hs.ConnAllowed(c.r.Request) {
		return &apiError{code: codeAuthFailed, msg: msgIPNotAllowed}
	}
	header := c.r.Header.Get(headerCookie)
	if c.api.cookies.FromHeader(loginedCookie, header) != nil {
		return nil
	}
	un := c.api.cookies.FromHeader(unloginCookie, header)
	if un == nil {
		un = c.api.cookies.Add(unloginCookie, unloginCookieLife)
		c.setHeader(headerSetCookie, un.Header(cookiePath))
	}
	c.val["cookie"] = un.Value()
	if secret := c.Value(secretArgName); secret != "" && secret == snap.Get(config.KeySecret) {
		delete(c.val, "cookie")
		return nil
	}
	return c.authError(msgLoginFirst)
}

// authError 构造带当前响应头和体的 -100 异常：官方版把抛异常时的 headerOut 和 val 一起带进响应。
func (c *call) authError(msg string) *apiError {
	body := make(map[string]any, len(c.val))
	for k, v := range c.val {
		body[k] = v
	}
	return &apiError{code: codeAuthFailed, msg: msg, headers: append([]httpx.Header(nil), c.headers...), body: body}
}

// login 对应 /index/api/login：客户端用「登录前 Cookie 值 + 密钥」算出摘要，对上了就换发登录后的 Cookie。
func (c *call) login() error {
	cm := c.api.cookies
	header := c.r.Header.Get(headerCookie)
	logined := cm.FromHeader(loginedCookie, header)
	if err := c.require(digestArgRequireTx); err != nil {
		return err
	}
	un := cm.FromHeader(unloginCookie, header)
	if un == nil || c.Value(digestArgName) != loginDigest(c.api.cfg.Snapshot().Get(config.KeySecret), un.Value()) {
		return c.loginMismatch(un, logined)
	}
	if logined == nil {
		logined = cm.Add(loginedCookie, loginedCookieLife)
		c.setHeader(headerSetCookie, logined.Header(cookiePath))
	}
	cm.Expire(un)
	c.addHeader(headerSetCookie, un.Header(cookiePath))
	return nil
}

// loginMismatch 处理摘要不对（或根本没有登录前 Cookie）：补发登录前 Cookie，作废已有的登录后 Cookie，返回 -100。
func (c *call) loginMismatch(un, logined *httpcookie.Cookie) error {
	cm := c.api.cookies
	if un == nil {
		un = cm.Add(unloginCookie, unloginCookieLife)
		c.setHeader(headerSetCookie, un.Header(cookiePath))
	}
	c.val["cookie"] = un.Value()
	if logined != nil {
		cm.Expire(logined)
		c.addHeader(headerSetCookie, logined.Header(cookiePath))
	}
	return c.authError(msgDigestMismatch)
}

// loginDigest 计算登录摘要：MD5("zlmediakit:" + 密钥 + ":" + 登录前 Cookie 值) 的小写十六进制。
func loginDigest(secret, cookie string) string {
	sum := md5.Sum([]byte(digestPrefix + secret + ":" + cookie)) //nolint:gosec // 与官方版保持一致
	return hex.EncodeToString(sum[:])
}

// logout 对应 /index/api/logout：作废登录后 Cookie；响应里总带一个登录前 Cookie，方便客户端接着登录。
func (c *call) logout() error {
	cm := c.api.cookies
	header := c.r.Header.Get(headerCookie)
	if logined := cm.FromHeader(loginedCookie, header); logined != nil {
		cm.Expire(logined)
		c.setHeader(headerSetCookie, logined.Header(cookiePath))
	} else {
		c.val["msg"] = msgNotLogined
	}
	un := cm.FromHeader(unloginCookie, header)
	if un == nil {
		un = cm.Add(unloginCookie, unloginCookieLife)
		c.setHeader(headerSetCookie, un.Header(cookiePath))
	}
	c.val["cookie"] = un.Value()
	return nil
}
