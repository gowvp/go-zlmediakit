package httpfile

import (
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpcookie"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
)

const (
	// cookieName 是文件访问鉴权结果的 Cookie 名。
	cookieName = "ZLM_HTTP_COOKIE"

	// msgIPNotAllowed 是客户端地址不在白名单里时回给客户端的正文。
	msgIPNotAllowed = "Your ip is not allowed to access the service."

	// maxCookieLife 是鉴权结果缓存时间的上限：Hook 返回负数时官方版会当成一个极大的有效期，这里取 100 年。
	maxCookieLife = 100 * 365 * 24 * time.Hour
)

// grant 是跟 Cookie 一起保存的鉴权结果：作用目录，以及上次鉴权失败的原因（空表示成功）。
// 播放 HLS 的 Cookie 还带着播放会话的状态（hls 不为空）。
type grant struct {
	path   string
	errMsg string
	hls    *hlsState
}

// Release 在 Cookie 过期或被删除时由 Cookie 管理器调用，结束 HLS 播放会话的统计。
func (g *grant) Release() {
	if g.hls != nil {
		g.hls.player.Release()
	}
}

// normalizeCookiePath 让授权目录统一以 / 结尾，避免 /pub 误命中 /pub_secret。
func normalizeCookiePath(p string) string {
	if p != "" && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// cookiePathMatch 判断请求路径是否落在 Cookie 的授权目录里；没有记录授权目录的 Cookie 对所有路径生效。
func cookiePathMatch(p, cookiePath string) bool {
	if cookiePath == "" || p == cookiePath {
		return true
	}
	return len(p) > len(cookiePath) && strings.HasPrefix(p, cookiePath) &&
		(strings.HasSuffix(cookiePath, "/") || p[len(cookiePath)] == '/')
}

// canAccess 判断客户端能否访问文件或目录：返回空串表示可以，否则是不能访问的原因；
// 第二个返回值不为空时，响应里要带上这个 Cookie（找到的缓存是按查询串追踪到的，或刚刚登记了新结果）。
// 步骤：先按请求头里的 Cookie 找缓存，找不到就按查询串找；找到且在授权目录内时，成功的结果直接用，
// 失败的结果在查询串没变时直接用；否则删掉旧缓存，向 Hook 重新询问（Hook 没开就只看 IP 白名单）。
func (h *Handler) canAccess(r *httpx.Request, tg target, dir bool) (string, *httpcookie.Cookie) {
	params := rawQuery(r.RequestURI)
	cookie := h.cookies.FromHeader(cookieName, r.Header.Get("Cookie"))
	byUID := false
	if cookie == nil && params != "" {
		cookie, byUID = h.cookies.GetByUID(cookieName, params), true
	}
	if cookie != nil {
		g := cookie.Attach().(*grant)
		if tg.dash && (g.hls == nil || g.hls.streamURL != tg.info.URL()) {
			// 普通文件、上级目录或其他虚拟主机的授权不足以播放这路流。
			return h.askPlay(r, tg, params)
		}
		if cookiePathMatch(tg.urlPath, g.path) && (g.errMsg == "" || params == "" || params == cookie.UID()) {
			if g.errMsg == "" && g.hls != nil {
				// 播放 HLS 的 Cookie 每用一次（取索引、取切片都算）就续期，并且每次响应都重新下发。
				cookie.Touch()
				byUID = true
			}
			return g.errMsg, ifTrue(byUID, cookie)
		}
		h.cookies.Delete(cookie)
	}
	return h.ask(r, tg, dir, params)
}

// ifTrue 在 ok 为真时返回 c，否则返回 nil。
func ifTrue(ok bool, c *httpcookie.Cookie) *httpcookie.Cookie {
	if ok {
		return c
	}
	return nil
}

// rawQuery 取请求目标里 ? 之后的原文（不解码，# 之后的内容也算在内）。
func rawQuery(requestURI string) string {
	_, q, _ := strings.Cut(requestURI, "?")
	return q
}

// ask 向 Hook 询问访问权限并登记结果；Hook 没开启时只按 IP 白名单判断，结果不缓存。
func (h *Handler) ask(r *httpx.Request, tg target, dir bool, params string) (string, *httpcookie.Cookie) {
	if tg.hls {
		return h.askPlay(r, tg, params)
	}
	if h.hooks == nil || !h.hooks.HTTPAccessEnabled() {
		if !h.hs.ClientAllowed(r.Request) {
			return msgIPNotAllowed, nil
		}
		return "", nil
	}
	res := h.hooks.HTTPAccess(r.Context(), hook.AccessRequest{
		Session: hook.Session{IP: h.hs.PeerIP(r.Request), Port: httpx.PeerPort(r.Request), ID: h.hs.SessionID(r.Request)},
		Path:    tg.urlPath, FilePath: tg.filePath, IsDir: dir, Params: params, Headers: httpx.HeaderMap(r.Request),
	})
	if res.Second == 0 {
		return res.Err, nil
	}
	scope := res.Path
	if scope == "" {
		scope = tg.urlPath
		if !dir {
			scope = scope[:strings.LastIndex(scope, "/")+1]
		}
	}
	life := maxCookieLife
	if res.Second > 0 {
		life = min(time.Duration(res.Second)*time.Second, maxCookieLife)
	}
	g := &grant{path: normalizeCookiePath(scope), errMsg: res.Err}
	return res.Err, h.cookies.AddFor(cookieName, params, life, g)
}
