package harness

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// notFoundLen 是基线 404 页面的字节数，也是它的 Content-Length。
var notFoundLen = len(notFoundBody)

// setHeader 把头列表里第一个同名（区分大小写）头的值改掉。
func setHeader(hs []Header, name, value string) {
	for i := range hs {
		if hs[i].Name == name {
			hs[i].Value = value
			return
		}
	}
	panic("基线里没有头 " + name)
}

// dropHeader 返回去掉第一个同名头之后的头列表。
func dropHeader(hs []Header, name string) []Header {
	i := slices.IndexFunc(hs, func(h Header) bool { return h.Name == name })
	if i < 0 {
		panic("基线里没有头 " + name)
	}
	return slices.Delete(hs, i, i+1)
}

// httpMutations 是第 1 条观测（404 页面，带重复头、Date、分块可能）上的变异。
var httpMutations = []mutation{
	{
		name: "http/状态码不同", mutate: editResp("/not_exist_path", func(r *wireResponse) { r.Status = 500 }),
		diff: lit(report(title1, `状态行: 期望 "HTTP/1.1 404 Not Found", 实际 "HTTP/1.1 500 Not Found"`)),
	},
	{
		name: "http/原因短语不同", mutate: editResp("/not_exist_path", func(r *wireResponse) { r.Reason = "Missing" }),
		diff: lit(report(title1, `状态行: 期望 "HTTP/1.1 404 Not Found", 实际 "HTTP/1.1 404 Missing"`)),
	},
	{
		name: "http/版本不同", mutate: editResp("/not_exist_path", func(r *wireResponse) { r.Version = "HTTP/1.0" }),
		diff: lit(report(title1, `状态行: 期望 "HTTP/1.1 404 Not Found", 实际 "HTTP/1.0 404 Not Found"`)),
	},
	{
		name: "http/少一个响应头", mutate: editResp("/not_exist_path", func(r *wireResponse) { r.Headers = dropHeader(r.Headers, "Server") }),
		diff: lit(report(title1, "响应头 缺少: Server: ZLMediaKit-4.0")),
	},
	{
		name: "http/多一个响应头", mutate: editResp("/not_exist_path", func(r *wireResponse) { r.Headers = append(r.Headers, Header{"X-Extra", "1"}) }),
		diff: lit(report(title1, "响应头 多出: X-Extra: 1")),
	},
	{
		name: "http/响应头值不同", mutate: editResp("/not_exist_path", func(r *wireResponse) { setHeader(r.Headers, "Content-Type", "text/plain") }),
		diff: lit(report(title1, `响应头 Content-Type: 期望 "text/html", 实际 "text/plain"`)),
	},
	{
		name: "http/响应头顺序不同", mutate: editResp("/not_exist_path", func(r *wireResponse) { r.Headers[0], r.Headers[1] = r.Headers[1], r.Headers[0] }),
		diff: lit(report(title1, "响应头 顺序不同: 期望 [Server Content-Type Connection Date Set-Cookie Set-Cookie Content-Length], 实际 [Content-Type Server Connection Date Set-Cookie Set-Cookie Content-Length]")),
	},
	{
		name: "http/重复头第二个不同", mutate: editResp("/not_exist_path", func(r *wireResponse) { r.Headers[5].Value = "b=3; path=/" }),
		diff: lit(report(title1, `响应头 Set-Cookie（第 2 个）: 期望 "b=2; path=/", 实际 "b=3; path=/"`)),
	},
	{
		name: "http/响应头名称大小写不同", mutate: editResp("/not_exist_path", func(r *wireResponse) { r.Headers[0].Name = "server" }),
		diff: lit(report(title1, `响应头 名称大小写不同: 期望 "Server", 实际 "server"`)),
	},
	{
		name: "http/Date不是HTTP日期", mutate: editResp("/not_exist_path", func(r *wireResponse) { setHeader(r.Headers, "Date", "yesterday") }),
		fatal: lit(`规范化 HTTP 观测 GET /not_exist_path: 内置规则: 响应头 Date 的值 "yesterday" 不是 HTTP-date 形状`),
	},
	{
		name: "http/体同长度内容不同", mutate: editBody("/not_exist_path", func(s string) string { return strings.Replace(s, "missing", "MISSING", 1) }),
		diff: lit(report(title1, `响应体 第 3 行第 7 列起不同: 期望 "<body>missing</body>", 实际 "<body>MISSING</body>"`)),
	},
	{
		name: "http/体变长连带长度头", mutate: editBody("/not_exist_path", func(s string) string { return strings.Replace(s, "missing", "missing!", 1) }),
		diff: lit(report(title1, clLine(notFoundLen, notFoundLen+1), `响应体 第 3 行第 14 列起不同: 期望 "<body>missing</body>", 实际 "<body>missing!</body>"`)),
	},
	{name: "http/改成分块传输", mutate: editResp("/not_exist_path", func(r *wireResponse) {
		r.Headers = append(dropHeader(r.Headers, "Content-Length"), Header{"Transfer-Encoding", "chunked"})
		r.Chunked = true
	}), diff: lit(report(title1, "响应头 缺少: Content-Length: "+strconv.Itoa(notFoundLen), "响应头 多出: Transfer-Encoding: chunked", "分块传输: 期望 false, 实际 true"))},
}

// 把 JSON 应答的某处改一改，用来制造值、键、数组、排版上的差异。
var (
	editID      = func(s string) string { return strings.Replace(s, "your_server_id", "your_server_ix", 1) }
	editKeyName = func(s string) string { return strings.Replace(s, `"mediaServerId"`, `"mediaServerIx"`, 1) }
	editExtra   = func(s string) string {
		return strings.Replace(s, `"your_server_id"`, "\"your_server_id\",\n\t\t\t\"extra\" : 1", 1)
	}
	editSecond = func(s string) string {
		return strings.Replace(s, "\t\t}\n\t]", "\t\t},\n\t\t{\n\t\t\t\"x\" : 1\n\t\t}\n\t]", 1)
	}
	editSpaces = func(s string) string { return strings.ReplaceAll(s, "\t", "    ") }
)

// cfgLen 返回把模板改过之后渲染出来的字节数，对应 Content-Length。
func cfgLen(r scenarioRun, edit func(string) string) int {
	return len(renderConfig(r.port, edit))
}

// jsonMutations 是第 2 条观测（getServerConfig，带两条规则）上的变异。
var jsonMutations = []mutation{
	{
		name: "json/值不同", mutate: editBody(configAPI, editID),
		diff: lit(report(title2, `响应体 data[0].mediaServerId: 期望 "your_server_id", 实际 "your_server_ix"`)),
	},
	{
		name: "json/缺键加多键", mutate: editBody(configAPI, editKeyName),
		diff: lit(report(title2, "响应体 data[0] 缺少键: mediaServerId", "响应体 data[0] 多出键: mediaServerIx")),
	},
	{
		name: "json/多出键连带长度头", mutate: editBody(configAPI, editExtra),
		diff: func(r scenarioRun) string {
			return report(title2, clLine(cfgLen(r, nil), cfgLen(r, editExtra)), "响应体 data[0] 多出键: extra")
		},
	},
	{
		name: "json/数组变长连带长度头", mutate: editBody(configAPI, editSecond),
		diff: func(r scenarioRun) string {
			return report(title2, clLine(cfgLen(r, nil), cfgLen(r, editSecond)), "响应体 data 数组长度不同: 期望 1, 实际 2")
		},
	},
	{
		name: "json/只有排版不同", mutate: editBody(configAPI, editSpaces),
		diff: func(r scenarioRun) string {
			return report(title2, clLine(cfgLen(r, nil), cfgLen(r, editSpaces)),
				`响应体 排版差异: 第 2 行第 1 列起不同: 期望 "\t\"code\" : 0,", 实际 "    \"code\" : 0,"`)
		},
	},
	{
		name: "json/Equals规则不满足", mutate: editBody(configAPI, func(s string) string { return strings.Replace(s, "@PORT@", "99999", 1) }),
		fatal: func(r scenarioRun) string {
			return fmt.Sprintf(`规范化 HTTP 观测 GET /index/api/getServerConfig?secret={{secret}}: 规则 #1（InBody）: 路径 data[0]["http.port"]: 期望 "%d", 实际 "99999"（规则原因: 端口由测试台分配）`, r.port)
		},
	},
	{
		name: "json/Shape规则不满足", mutate: editBody(configAPI, func(s string) string { return strings.Replace(s, "@COOKIE@", "ZZZZ", 1) }),
		fatal: lit(`规范化 HTTP 观测 GET /index/api/getServerConfig?secret={{secret}}: 规则 #2（InBody）: 路径 data[0].cookie: 实际 "ZZZZ" 不匹配 Shape "[0-9a-f]{8}"（规则原因: 每次响应随机生成）`),
	},
	{
		name: "json/规则没有命中", mutate: editBody(configAPI, func(s string) string { return strings.Replace(s, `"cookie"`, `"cookix"`, 1) }),
		fatal: lit(`规范化 HTTP 观测 GET /index/api/getServerConfig?secret={{secret}}: 规则 #2（InBody）没有命中任何值（规则原因: 每次响应随机生成）`),
	},
	{
		name: "json/规则里有未定义的变量", mutate: func(m *model) { m.opts.badVar = true },
		fatal: lit(`规范化 HTTP 观测 GET /index/api/getServerConfig?secret={{secret}}: 规则 #1（InBody）: 路径 data[0]["http.port"]: 未知变量 "nope"`),
	},
}
