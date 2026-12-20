package netx

import (
	"context"
	"net"
	"strconv"
	"time"
)

// hostPort 把监听地址和端口拼成 net 包认的地址串；host 为空时按官方版默认的通配地址处理。
func hostPort(host string, port uint16) string {
	if host == "" {
		host = wildcardHost
	}
	return net.JoinHostPort(host, strconv.Itoa(int(port)))
}

// ListenTCP 监听 TCP 端口。host 为 "::" 或空时是双栈通配，"0.0.0.0" 时只收 IPv4。
// 套接字选项和官方版一致：SO_REUSEADDR 由 Go 标准库在类 Unix 系统上默认设置；
// Windows 上不设置（那里的 SO_REUSEADDR 允许抢占别人的端口，不是地址复用）。
func ListenTCP(ctx context.Context, host string, port uint16) (net.Listener, error) {
	var lc net.ListenConfig
	return lc.Listen(ctx, "tcp", hostPort(host, port))
}

// ListenUDP 监听 UDP 端口。Linux、macOS 上同时设置 SO_REUSEADDR 和 SO_REUSEPORT
// （官方版每个事件线程各绑一个套接字，靠它共用同一个端口），Windows 上不设置。
func ListenUDP(ctx context.Context, host string, port uint16) (net.PacketConn, error) {
	lc := net.ListenConfig{Control: reuseControl}
	return lc.ListenPacket(ctx, udpNetwork(host), hostPort(host, port))
}

// DialTCPFrom 主动连接对端，并且用指定的本地端口（通配地址）发起连接，对端据此认出是同一个收流端口。
// 类 Unix 系统上同时打开 SO_REUSEADDR 和 SO_REUSEPORT，因为同一个端口刚被 UDP 套接字用过。
// timeout 为 0 表示不限时。remote 是 host:port 形式。
func DialTCPFrom(ctx context.Context, localPort uint16, remote string, timeout time.Duration) (net.Conn, error) {
	d := net.Dialer{
		LocalAddr: &net.TCPAddr{Port: int(localPort)},
		Timeout:   timeout,
		Control:   reuseControl,
	}
	return d.DialContext(ctx, "tcp", remote)
}

// ListenUDPPlain 监听 UDP 端口，不设置任何地址复用选项：端口已被占用时直接失败。
// 官方版在 re_use_port 为假时就是这样绑定的。
func ListenUDPPlain(ctx context.Context, host string, port uint16) (net.PacketConn, error) {
	var lc net.ListenConfig
	return lc.ListenPacket(ctx, udpNetwork(host), hostPort(host, port))
}

// udpNetwork 保留显式配置的 IPv4 通配地址。Go 用 udp 监听 0.0.0.0 时可能选用双栈套接字，导致本机地址变成 ::。
func udpNetwork(host string) string {
	if host == "0.0.0.0" {
		return "udp4"
	}
	return "udp"
}
