package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// apiCommonRules 适用于多数需 secret 的 API 响应。未登录访问时服务端会下发一个随机 cookie，
// 值是 32 位小写十六进制（12 个随机字节加 4 个计数字节的 md5），有效期是当前时间加 60 秒。
// 拆成两条规则分别规范化随机值和当前时间，金样里保留 ZLM_UNLOGIN=<ignored:cookie>;expires=<ignored:date>;path=/ 的完整结构，
// 所以 cookie 名、属性顺序、path 写法变了都会被比对出来。
func apiCommonRules() []harness.Rule {
	return []harness.Rule{
		{
			In: harness.InHeader("Set-Cookie"), Regex: `^ZLM_UNLOGIN=([^;]*);`, Shape: `[a-f0-9]{32}`, Tag: "cookie",
			Reason: "未登录访问时 Set-Cookie 的 ZLM_UNLOGIN 值是随机的 32 位小写十六进制",
		},
		{
			In: harness.InHeader("Set-Cookie"), Regex: `;expires=([^;]*);path=/$`, Shape: harness.HTTPDateShape, Tag: "date",
			Reason: "未登录访问时 Set-Cookie 的过期时间是当前 GMT 时间加 60 秒，只验证为 HTTP 日期格式",
		},
	}
}

// helpThreadsRules 规范化 --help 里 -t 的默认值：它是机器的逻辑 CPU 数（上游用 thread::hardware_concurrency()），
// 官方版跑在 Docker 虚拟机里，Go 版跑在宿主机上，换一台机器数值就变。数字后面要补空格把“选填”列对齐，
// 位数不同补的空格数也不同，所以数字和补的空格一起圈进去；这一列其余各行的对齐仍然逐字比对。
func helpThreadsRules() []harness.Rule {
	return []harness.Rule{{
		In: harness.InStdout, Regex: `--threads +有参 +默认:([0-9]+ {2,})选填`, Shape: `[0-9]+ {2,}`, Tag: "threads",
		Reason: "-t 的默认值是机器的逻辑 CPU 数，官方版（Docker 虚拟机）和 Go 版（宿主机）不同，只验证为数字加对齐空格",
	}}
}

// apiReq 构造带 Host 头的 API 请求。
func apiReq(name string) harness.Request {
	return harness.Request{
		Method:  "GET",
		Target:  harness.API(name).Target,
		Headers: []harness.Header{{Name: "Host", Value: "{{host}}"}},
	}
}

// serverConfigRules 把 getServerConfig 中随测试台变化的键替换为变量占位符。
func serverConfigRules() []harness.Rule {
	return []harness.Rule{
		{In: harness.InBody, Path: `data[0]["general.mediaServerId"]`, Equals: "{{mediaServerId}}", Reason: "测试注入 mediaServerId"},
		{In: harness.InBody, Path: `data[0]["http.port"]`, Equals: "{{http.port}}", Reason: "HTTP 端口由测试台分配"},
		{In: harness.InBody, Path: `data[0]["http.sslport"]`, Equals: "{{http.sslport}}", Reason: "HTTPS 端口由测试台分配"},
		{In: harness.InBody, Path: `data[0]["rtmp.port"]`, Equals: "{{rtmp.port}}", Reason: "RTMP 端口由测试台分配"},
		{In: harness.InBody, Path: `data[0]["rtsp.port"]`, Equals: "{{rtsp.port}}", Reason: "RTSP 端口由测试台分配"},
		{In: harness.InBody, Path: `data[0]["rtp_proxy.port"]`, Equals: "{{rtp_proxy.port}}", Reason: "RTP 代理端口由测试台分配"},
		{In: harness.InBody, Path: `data[0]["rtp_proxy.port_range"]`, Equals: "{{rtp_proxy.port_range}}", Reason: "RTP 端口段由测试台分配"},
		{In: harness.InBody, Path: `data[0]["rtc.port"]`, Equals: "{{rtc.port}}", Reason: "WebRTC UDP 端口由测试台分配"},
		{In: harness.InBody, Path: `data[0]["rtc.tcpPort"]`, Equals: "{{rtc.tcpPort}}", Reason: "WebRTC TCP 端口由测试台分配"},
		{In: harness.InBody, Path: `data[0]["rtc.port_range"]`, Equals: "{{rtc.port_range}}", Reason: "TURN 端口段由测试台分配"},
		{In: harness.InBody, Path: `data[0]["srt.port"]`, Equals: "{{srt.port}}", Reason: "SRT 端口由测试台分配"},
	}
}

// ignoredNumberBodyLengthRule 返回 Content-Length 的规范化规则。体里被 Shape 规则抹掉的数字位数会随运行时刻变化
// （比如 delay 从 0 变成 12 就多两个字节），体的字节数和 Content-Length 也跟着变，机器一忙就会误报；
// 所以这个头只验证为数字，体里其余字节仍然逐字比对，头和体的长度是否一致由 HTTP 解析保证。
func ignoredNumberBodyLengthRule(fields string) harness.Rule {
	return harness.Rule{
		In: harness.InHeader("Content-Length"), Shape: `[0-9]+`, Tag: "content_length",
		Reason: "体里被忽略的数值（" + fields + "）位数会随运行时刻变化，Content-Length 随之变化；体的其余字节仍逐字比对",
	}
}

// threadsLoadRules 忽略 getThreadsLoad 中会抖动的采样数值。
func threadsLoadRules() []harness.Rule {
	return []harness.Rule{
		{In: harness.InBody, Path: `data[*].delay`, Shape: `[0-9]+`, Tag: "delay", Reason: "采样 delay 随就绪时刻变化，只验证为数字"},
		{In: harness.InBody, Path: `data[*].load`, Shape: `[0-9]+`, Tag: "load", Reason: "采样 load 随就绪时刻变化"},
		{In: harness.InBody, Path: `data[*].fd_count`, Shape: `[0-9]+`, Tag: "fd_count", Reason: "fd_count 随轮询瞬间变化"},
		ignoredNumberBodyLengthRule("delay、load、fd_count"),
	}
}

// statisticRules 忽略 getStatistic 中随运行时刻变化的计数。这些都是“查询那一瞬间还活着的对象个数”，
// 和缓冲分配、连接收发、Hook 回调是否结束的先后有关，机器一忙数值就会差一两个；
// ADR-020 规定 UdpServer 只比数字，Frame、MediaSource、UdpSession 等仍逐值比对。
func statisticRules() []harness.Rule {
	return []harness.Rule{
		{In: harness.InBody, Path: "data.Buffer", Shape: `[0-9]+`, Tag: "buffer", Reason: "内存统计随运行时刻变化，只验证为非负整数"},
		{In: harness.InBody, Path: "data.BufferLikeString", Shape: `[0-9]+`, Tag: "buffer_like_string", Reason: "字符串缓冲个数随请求处理瞬间变化"},
		{In: harness.InBody, Path: "data.BufferList", Shape: `[0-9]+`, Tag: "buffer_list", Reason: "发送队列里的缓冲个数随响应是否正在发送变化"},
		{In: harness.InBody, Path: "data.BufferRaw", Shape: `[0-9]+`, Tag: "buffer_raw", Reason: "原始缓冲个数随收发瞬间变化，机器忙时会差一两个"},
		{In: harness.InBody, Path: "data.Socket", Shape: `[0-9]+`, Tag: "socket", Reason: "连接数随运行时刻变化"},
		{In: harness.InBody, Path: "data.TcpClient", Shape: `[0-9]+`, Tag: "tcp_client", Reason: "Hook 回调的 HTTP 客户端在回调还没结束时存在，机器忙时可能是 1"},
		{In: harness.InBody, Path: "data.TcpServer", Shape: `[0-9]+`, Tag: "tcp_srv", Reason: "TcpServer 计数随就绪轮询变化"},
		{In: harness.InBody, Path: "data.TcpSession", Shape: `[0-9]+`, Tag: "tcp_session", Reason: "存活的 TCP 会话数随就绪探测连接是否已被服务端回收变化"},
		{In: harness.InBody, Path: "data.UdpServer", Shape: `[0-9]+`, Tag: "udp_server", Reason: "ADR-020：官方版按线程复制 UDP 服务对象，Go 版共用一个监听端口，只比较非负整数"},
		ignoredNumberBodyLengthRule("上面这些计数"),
	}
}

// wrongSecretRules 规范化鉴权失败响应里的随机 cookie。
func wrongSecretRules() []harness.Rule {
	return []harness.Rule{
		{In: harness.InBody, Path: "cookie", Shape: `[a-f0-9]{32}`, Tag: "cookie", Reason: "错误 secret 时 cookie 为 32 位小写十六进制随机串"},
	}
}

// hookServerStartedRules 规范化 on_server_started 扁平 JSON 体里的密钥、端口与 Hook URL。
func hookServerStartedRules() []harness.Rule {
	return []harness.Rule{
		{In: harness.InHeader("Host"), Equals: "{{hook.host}}", Reason: "容器访问宿主 Hook 的主机名与端口"},
		{
			In: harness.InHeader("Content-Length"), Shape: `[0-9]+`, Tag: "content_length",
			Reason: "体里有 Hook 回调地址，官方版是 host.docker.internal、Go 版是 127.0.0.1，字节数不同；体本身逐字比对，这里只验证有这个头且是数字",
		},
		{In: harness.InBody, Path: `["api.secret"]`, Equals: "{{secret}}", Reason: "Hook 体携带注入的 api.secret"},
		{In: harness.InBody, Path: "mediaServerId", Equals: "{{mediaServerId}}", Reason: "mediaServerId 与配置一致"},
		{In: harness.InBody, Path: `["http.port"]`, Equals: "{{http.port}}", Reason: "HTTP 端口与分配一致"},
		{In: harness.InBody, Path: `["http.sslport"]`, Equals: "{{http.sslport}}", Reason: "HTTPS 端口与分配一致"},
		{In: harness.InBody, Path: `["rtmp.port"]`, Equals: "{{rtmp.port}}", Reason: "RTMP 端口与分配一致"},
		{In: harness.InBody, Path: `["rtsp.port"]`, Equals: "{{rtsp.port}}", Reason: "RTSP 端口与分配一致"},
		{In: harness.InBody, Path: `["rtp_proxy.port"]`, Equals: "{{rtp_proxy.port}}", Reason: "RTP 代理端口与分配一致"},
		{In: harness.InBody, Path: `["rtp_proxy.port_range"]`, Equals: "{{rtp_proxy.port_range}}", Reason: "RTP 端口段与分配一致"},
		{In: harness.InBody, Path: `["rtc.port"]`, Equals: "{{rtc.port}}", Reason: "WebRTC UDP 端口与分配一致"},
		{In: harness.InBody, Path: `["rtc.tcpPort"]`, Equals: "{{rtc.tcpPort}}", Reason: "WebRTC TCP 端口与分配一致"},
		{In: harness.InBody, Path: `["rtc.port_range"]`, Equals: "{{rtc.port_range}}", Reason: "TURN 端口段与分配一致"},
		{In: harness.InBody, Path: `["srt.port"]`, Equals: "{{srt.port}}", Reason: "SRT 端口与分配一致"},
		{In: harness.InBody, Path: `["hook.on_server_started"]`, Equals: "{{hook.base}}/on_server_started", Reason: "回调 URL 中 Hook 端口随测试台变化"},
	}
}

// hookConfigRules 为冒烟用例里已开启的 hook.on_* 回显 URL 生成 Equals 规则（默认仅 on_server_started）。
func hookConfigRules(t *testing.T) []harness.Rule {
	t.Helper()
	return []harness.Rule{{
		In: harness.InBody, Path: `data[0]["hook.on_server_started"]`,
		Equals: "{{hook.base}}/on_server_started", Reason: "getServerConfig 回显的 Hook URL 端口随测试台 Hook 监听端口变化",
	}}
}
