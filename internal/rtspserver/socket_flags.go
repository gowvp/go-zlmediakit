package rtspserver

import (
	"crypto/tls"
	"net"
)

// setSocketFlags 在回复 PLAY（以及 TCP 推流的 RECORD）之后，按 general.mergeWriteMS 是否开启来调整 TCP 套接字：
// 开启合并写时关掉 TCP_NODELAY，Linux 上再打开 TCP_CORK，让内核把相邻的小包拼到一起发，
// 和官方版发送时带 MSG_MORE 的效果一致；没开合并写时保持默认，不碰套接字。
// 回复之后才设置，保证控制响应本身不会被拖延。
func (s *session) setSocketFlags() {
	if s.srv.merge().MergeWriteMS <= 0 {
		return
	}
	if tcp := underlyingTCP(s.conn.Conn); tcp != nil {
		applyMergeSocketFlags(tcp)
	}
}

// underlyingTCP 剥掉 TLS 等外壳，找出真正的 TCP 连接；找不到（比如 HTTP 隧道的内存管道）返回 nil。
func underlyingTCP(c net.Conn) *net.TCPConn {
	for range 4 {
		switch v := c.(type) {
		case *net.TCPConn:
			return v
		case *tls.Conn:
			c = v.NetConn()
		case interface{ NetConn() net.Conn }:
			c = v.NetConn()
		default:
			return nil
		}
	}
	return nil
}
