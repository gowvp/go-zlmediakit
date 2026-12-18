package httpx

import (
	"net/http"
	"strings"
)

const (
	// keyAllowOrigins 是允许跨域的来源列表配置键。
	keyAllowOrigins = "http.allow_origins"

	// preflightMethods 是预检响应里允许的方法列表。
	preflightMethods = "GET, POST, PUT, HEAD, OPTIONS, DELETE"

	// preflightMaxAge 是预检结果的缓存秒数（1 天）。
	preflightMaxAge = "86400"
)

// originAllowed 判断请求的 Origin 能否跨域：列表里有 * 就全部允许，否则要在列表里（不区分大小写，列表项两端的空白去掉）。
// 列表每次从当前配置读取，重载后立即生效。
func (s *Server) originAllowed(origin string) bool {
	if origin == "" {
		return false
	}
	for item := range strings.SplitSeq(s.cfg.Snapshot().Get(keyAllowOrigins), ",") {
		item = strings.TrimSpace(item)
		if item == "*" || (item != "" && equalFoldASCII(item, origin)) {
			return true
		}
	}
	return false
}

// preflightHeaders 返回 OPTIONS 预检响应里的跨域头：Origin 允许时回显来源，并回显请求里声明的头（没声明就写 *）；
// 不允许时返回 nil，响应里只有 Allow。
func (s *Server) preflightHeaders(r *http.Request) []Header {
	origin := r.Header.Get("Origin")
	if !s.originAllowed(origin) {
		return nil
	}
	allowHeaders := r.Header.Get("Access-Control-Request-Headers")
	if allowHeaders == "" {
		allowHeaders = "*"
	}
	return []Header{
		{"Access-Control-Allow-Origin", origin},
		{"Access-Control-Allow-Credentials", "true"},
		{"Access-Control-Allow-Headers", allowHeaders},
		{"Access-Control-Allow-Methods", preflightMethods},
		{"Access-Control-Max-Age", preflightMaxAge},
		{"Vary", "Origin"},
	}
}
