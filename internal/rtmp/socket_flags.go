package rtmp

import (
	"crypto/tls"
	"net"
)

// setSocketFlags 只在推流或播放成功时读取配置，让旧连接保留原来的发送方式。
// 状态和配置帧先发出去，避免套接字合并推迟开播确认。设置失败时和官方一样保留连接。
func (s *session) setSocketFlags() {
	if s.closing || s.srv.cfg().MergeWriteMS <= 0 {
		return
	}
	s.flush()
	if s.closing {
		return
	}
	conn := s.conn.Conn
	if secure, ok := conn.(*tls.Conn); ok {
		conn = secure.NetConn()
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		if err := tcp.SetNoDelay(false); err != nil {
			s.log.Warn("关闭 RTMP 的 TCP_NODELAY 失败", "err", err)
		}
		if err := enableCork(tcp); err != nil {
			s.log.Warn("设置 RTMP 的 TCP_CORK 失败", "err", err)
		}
	}
}
