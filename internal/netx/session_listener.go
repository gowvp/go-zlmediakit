package netx

import (
	"crypto/tls"
	"net"
	"time"
)

// sessionIDer 是登记过会话的连接对外提供会话 id 的方法。
type sessionIDer interface{ SessionID() string }

// SessionListener 包装监听器：接受到的每条连接都登记进会话表（getAllSession、kick_session 能看到和踢掉），
// 连接关闭时注销。给标准库 http.Server 这类自己接受连接的服务用。
// 连接的对象计数已经由 TrackListener 统计，这里只登记会话，不重复计数；
// 要放在 TLS 外面时必须先登记再套 TLS，这样 http.Server 看到的仍是 *tls.Conn。
func SessionListener(ln net.Listener, reg *Registry, kind string) net.Listener {
	return &sessionListener{Listener: ln, reg: reg, kind: kind}
}

type sessionListener struct {
	net.Listener
	reg  *Registry
	kind string
}

// Accept 接受一条连接并登记会话；包装保留 *net.TCPConn 的 ReadFrom、CloseWrite，文件下载的零拷贝不受影响。
func (l *sessionListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	info := SessionInfo{Kind: l.kind, Proto: TCP, CreatedAt: time.Now()}
	info.LocalIP, info.LocalPort = splitAddr(c.LocalAddr())
	info.PeerIP, info.PeerPort = splitAddr(c.RemoteAddr())
	id, remove := l.reg.Attach(info, rawFD(c), func() {
		_ = c.Close() // 尽力清理：踢人时关闭连接，读写会随之报错退出
	})
	if tc, ok := c.(*trackedTCPConn); ok {
		return &sessionTCPConn{trackedTCPConn: tc, id: id, remove: remove}, nil
	}
	return &sessionConn{Conn: c, id: id, remove: remove}, nil
}

// sessionTCPConn 是登记了会话的 TCP 连接，只改 Close，其余方法沿用内嵌的连接。
type sessionTCPConn struct {
	*trackedTCPConn
	id     string
	remove func() // 注销会话，可以重复调用
}

// SessionID 返回这条连接在会话表里的 id。
func (c *sessionTCPConn) SessionID() string { return c.id }

// Close 先注销会话再关闭连接。
func (c *sessionTCPConn) Close() error {
	c.remove()
	return c.trackedTCPConn.Close()
}

// sessionConn 是登记了会话的通用连接，用于不是 TCP 的连接（比如测试里的内存管道）。
type sessionConn struct {
	net.Conn
	id     string
	remove func() // 注销会话，可以重复调用
}

// SessionID 返回这条连接在会话表里的 id。
func (c *sessionConn) SessionID() string { return c.id }

// Close 先注销会话再关闭连接。
func (c *sessionConn) Close() error {
	c.remove()
	return c.Conn.Close()
}

// ConnSessionID 返回连接在会话表里的 id；连接没有登记过（或 TLS 下面不是登记连接）返回空串。
// http.Server 拿到的是 *tls.Conn 时，会话登记在它下面的明文 TCP 连接上，所以要先剥掉 TLS 层。
func ConnSessionID(c net.Conn) string {
	if secure, ok := c.(*tls.Conn); ok {
		c = secure.NetConn()
	}
	if s, ok := c.(sessionIDer); ok {
		return s.SessionID()
	}
	return ""
}
