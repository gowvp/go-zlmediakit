// Package netx 提供网络监听与会话管理：根据配置算出要监听的端口、按官方版的套接字选项监听、
// 管理 TCP/UDP 会话（登记、踢人、空闲超时、发送超时），以及把 Go 的网络错误换成官方版的错误文字。
package netx

import "github.com/gowvp/go-zlmediakit/internal/config"

// Proto 是传输层协议。
type Proto string

const (
	// TCP 表示流式连接。
	TCP Proto = "tcp"
	// UDP 表示数据报。
	UDP Proto = "udp"
)

const (
	// wildcardHost 是官方版不带 host 启动的服务（信令、ICE）使用的监听地址，双栈通配。
	wildcardHost = "::"
	// keyListenIP 是全局监听地址的配置键。
	keyListenIP = "general.listen_ip"
)

// Endpoint 描述一个要监听的端点：谁用、哪种协议、哪个端口、绑定到哪个地址。
type Endpoint struct {
	Name  string // 用途，如 "http"、"rtsp"，稳定不变，供启动代码按名字挂接服务
	Proto Proto
	Port  uint16
	Host  string // 绑定地址；通配地址是 "::"，监听时由 Go 自动做双栈
}

// layoutRule 是一条「配置键 → 端点」的规则，规则顺序就是官方版 main 里的启动顺序。
type layoutRule struct {
	name    string
	key     string
	proto   Proto
	ownHost bool // true 表示用全局 general.listen_ip，false 表示官方版不传 host（用通配地址）
}

// layoutRules 列出所有由配置驱动的监听端点。
// SRT（srt.port 的 UDP 服务）是永久不做的功能，所以不在表里，登记在 docs/deviations.md。
// rtp_proxy.port 同时开 TCP 和 UDP 两个端点，所以有两条规则。
var layoutRules = []layoutRule{
	{name: "rtsp", key: "rtsp.port", proto: TCP, ownHost: true},
	{name: "rtsps", key: "rtsp.sslport", proto: TCP, ownHost: true},
	{name: "rtmp", key: "rtmp.port", proto: TCP, ownHost: true},
	{name: "rtmps", key: "rtmp.sslport", proto: TCP, ownHost: true},
	{name: "http", key: "http.port", proto: TCP, ownHost: true},
	{name: "https", key: "http.sslport", proto: TCP, ownHost: true},
	{name: "shell", key: "shell.port", proto: TCP, ownHost: true},
	{name: "rtp_proxy", key: "rtp_proxy.port", proto: TCP, ownHost: true},
	{name: "rtp_proxy", key: "rtp_proxy.port", proto: UDP, ownHost: true},
	{name: "rtc", key: "rtc.port", proto: UDP, ownHost: true},
	{name: "rtc", key: "rtc.tcpPort", proto: TCP, ownHost: true},
	{name: "signaling", key: "rtc.signalingPort", proto: TCP},
	{name: "signaling_ssl", key: "rtc.signalingSslPort", proto: TCP},
	{name: "ice", key: "rtc.icePort", proto: UDP},
	{name: "ice", key: "rtc.iceTcpPort", proto: TCP},
}

// Layout 根据配置算出要监听的全部端点，端口是 0 的服务不监听，顺序和官方版启动顺序一致。
// 端口按官方版的 uint16 转换规则读取（见 config.Uint16），所以 "80abc"、超范围的值也和官方版同样处理。
// 做成纯函数是为了能用官方版录下来的端口集合逐项对照，不用真的开端口。
func Layout(snap *config.Snapshot) []Endpoint {
	listenIP := snap.Get(keyListenIP)
	var out []Endpoint
	for _, r := range layoutRules {
		port := snap.Uint16(r.key)
		if port == 0 {
			continue
		}
		host := wildcardHost
		if r.ownHost {
			host = listenIP
		}
		out = append(out, Endpoint{Name: r.name, Proto: r.proto, Port: port, Host: host})
	}
	return out
}
