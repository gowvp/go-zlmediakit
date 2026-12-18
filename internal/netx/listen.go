package netx

import (
	"context"
	"net"
	"strconv"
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
	return lc.ListenPacket(ctx, "udp", hostPort(host, port))
}
