package netx

import (
	"context"
	"net"

	"github.com/gowvp/go-zlmediakit/internal/loadgroup"
	"github.com/gowvp/go-zlmediakit/internal/stat"
)

// TrackListener 包装监听器，让负载统计分组（getThreadsLoad、getWorkThreadsLoad 的 fd_count）能反映它的连接：
// 监听器自己在每个分组里各登记 1 个描述符（官方版每个线程都复制一份监听套接字），
// 每条接受到的连接挂到当前最空的分组上，连接关闭时撤销；监听器关闭时撤销自己的登记。
// pool 和 stats 都为空时原样返回 ln，不做统计。
// 给标准库 http.Server 这类自己接受连接的服务用；TCPServer 有自己的登记，不要再包一层。
func TrackListener(ln net.Listener, pool *loadgroup.Pool, stats *stat.Registry) net.Listener {
	if pool == nil && stats == nil {
		return ln
	}
	release := stats.Track(stat.TcpServer, stat.Socket)
	if pool != nil {
		drop, untrack := release, pool.TrackListener()
		release = func() { drop(); untrack() }
	}
	return &trackedListener{Listener: ln, pool: pool, stats: stats, release: release}
}

// trackedListener 是登记了连接的监听器，只改 Accept 和 Close，其余方法沿用原监听器。
type trackedListener struct {
	net.Listener
	stats   *stat.Registry
	pool    *loadgroup.Pool
	release func() // 撤销监听器自己在各分组里的登记，可以重复调用
}

// Accept 接受一条连接并登记到最空的分组；接受失败时原样返回错误，什么也不登记。
// TCP 连接用嵌入 *net.TCPConn 的包装，这样 ReadFrom（文件下载走零拷贝）、CloseWrite（半关闭）等方法都保留；
// 其它类型的连接（比如测试里的内存管道）用通用包装。
func (l *trackedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	release := l.stats.Track(stat.TcpSession, stat.Socket)
	if l.pool != nil {
		drop, untrack := release, l.pool.Assign().Track()
		release = func() { drop(); untrack() }
	}
	if tc, ok := c.(*net.TCPConn); ok {
		return &trackedTCPConn{TCPConn: tc, release: release}, nil
	}
	return &trackedConn{Conn: c, release: release}, nil
}

// Close 先撤销监听器自己的登记，再关闭原监听器。重复关闭只撤销一次，原监听器的重复关闭错误照常返回。
func (l *trackedListener) Close() error {
	l.release()
	return l.Listener.Close()
}

// trackedTCPConn 是登记了的 TCP 连接，只改 Close，其余方法都来自内嵌的 *net.TCPConn。
type trackedTCPConn struct {
	*net.TCPConn
	release func() // 撤销这条连接的登记，可以重复调用
}

// Close 撤销登记再关闭连接；重复关闭只撤销一次，不会把计数减多。
func (c *trackedTCPConn) Close() error {
	c.release()
	return c.TCPConn.Close()
}

// TrackDial 复用 HTTP 客户端已有的拨号策略，连接池重用时不会反复增加计数。
func TrackDial(dial func(context.Context, string, string) (net.Conn, error), stats *stat.Registry) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return TrackClient(conn, stats), nil
	}
}

// TrackClient 在主动拨号成功后跟踪实际连接，协议握手失败也随底层关闭释放。
func TrackClient(c net.Conn, stats *stat.Registry) net.Conn {
	if stats == nil {
		return c
	}
	return &trackedConn{Conn: c, release: stats.Track(stat.TcpClient, stat.Socket)}
}

// trackedConn 是登记了的通用连接，用于不是 *net.TCPConn 的连接。
type trackedConn struct {
	net.Conn
	release func() // 撤销这条连接的登记，可以重复调用
}

// Close 撤销登记再关闭连接；重复关闭只撤销一次，不会把计数减多。
func (c *trackedConn) Close() error {
	c.release()
	return c.Conn.Close()
}

// TrackPacket 让计数跟随套接字关闭，对讲借用 UDP 端口时不会提前扣减。
func TrackPacket(pc net.PacketConn, release func()) net.PacketConn {
	return &trackedPacket{PacketConn: pc, release: release}
}

type trackedPacket struct {
	net.PacketConn
	release func()
}

// Close 保留原始关闭结果，计数表返回的撤销函数允许多次调用。
func (c *trackedPacket) Close() error {
	c.release()
	return c.PacketConn.Close()
}
