package rtmp

import (
	"crypto/tls"
	"net"
)

// setSocketFlags 只在推流或播放成功时读取配置，让旧连接保留原来的发送方式。
// 推流成功后立即启用；播放端有旧 GOP 时在重放完成后再启用。
func (s *session) setSocketFlags() {
	if s.closing || s.srv.cfg().MergeWriteMS <= 0 {
		return
	}
	s.setMergedSocket(true)
}

// setMergedSocket 先刷出已有数据，再切换连接发送模式，避免合并推迟开播确认和历史回放。
// 只在会话主循环调用，设置失败时保留连接。
func (s *session) setMergedSocket(merged bool) {
	if s.closing {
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
		if !merged {
			if err := setCork(tcp, false); err != nil {
				s.log.Warn("解除 RTMP 的 TCP_CORK 失败", "err", err)
			}
		}
		if err := tcp.SetNoDelay(!merged); err != nil {
			s.log.Warn("设置 RTMP 的 TCP_NODELAY 失败", "err", err)
		}
		if merged {
			if err := setCork(tcp, true); err != nil {
				s.log.Warn("设置 RTMP 的 TCP_CORK 失败", "err", err)
			}
		}
		s.socketMerged = merged
	}
}

// startPlaybackSocketMode 仅等待订阅时已入队的历史；再次 Play 同样先低延迟重放。
func (s *session) startPlaybackSocketMode() {
	if s.srv.cfg().MergeWriteMS <= 0 {
		return
	}
	s.replayBeforeMerge = s.sub.ReplayLen()
	if s.replayBeforeMerge == 0 {
		s.setMergedSocket(true)
	} else if s.socketMerged {
		s.setMergedSocket(false)
	}
}
