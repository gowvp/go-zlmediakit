package httpx

import "net/http"

// HeaderMap 取请求头给 Hook：名字用标准库规范化后的写法，每个头取第一个值；Host 不在标准库的头表里，要补上。
func HeaderMap(r *http.Request) map[string]string {
	out := make(map[string]string, len(r.Header)+1)
	for name, vals := range r.Header {
		if len(vals) > 0 {
			out[name] = vals[0]
		}
	}
	if r.Host != "" {
		out["Host"] = r.Host
	}
	return out
}
