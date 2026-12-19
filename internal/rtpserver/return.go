package rtpserver

import (
	"net"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// ReceiveBack 将发送器连接复用为独立收流会话，不重复监听端口；TCP 继续使用已有的长度解帧逻辑。
func (m *Manager) ReceiveBack(tuple media.MediaTuple, tcp net.Conn, udp net.PacketConn, peer net.Addr) error {
	var local net.Addr
	var closeConn func()
	if tcp != nil {
		local, peer = tcp.LocalAddr(), tcp.RemoteAddr()
		closeConn = func() { closeQuiet(tcp) }
	} else {
		local = udp.LocalAddr()
		closeConn = func() { closeQuiet(udp) }
	}
	sess := newSession(m.env, tcp == nil, sockInfoOf(local, peer, tuple.Stream), tuple, 0, TrackAll, nil)
	sess.closeFn = closeConn
	err := readReturn(sess, tcp, udp, peer)
	sess.onClose(err)
	return err
}

// readReturn 按连接顺序处理反向数据，只接收约定 UDP 对端发来的包，直到连接关闭或收流失败。
func readReturn(sess *session, tcp net.Conn, udp net.PacketConn, peer net.Addr) error {
	buf := make([]byte, readBufSize)
	for {
		var n int
		var err error
		if tcp != nil {
			n, err = tcp.Read(buf)
		} else {
			var addr net.Addr
			n, addr, err = udp.ReadFrom(buf)
			if err == nil && addr.String() != peer.String() {
				continue
			}
		}
		if n > 0 {
			if e := sess.onRecv(buf[:n]); e != nil {
				return e
			}
		}
		if err != nil {
			return err
		}
	}
}
