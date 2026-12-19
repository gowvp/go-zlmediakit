package rtspserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
	"golang.org/x/net/ipv4"
)

// groupAttempts 对应官方地址分配器的首次尝试和十次重试。
const groupAttempts = 11

// Multicast 在 RTSP 和 RTSPS 监听之间共享组播地址，RTCP 端口按本机 IP 和轨道号复用。
type Multicast struct {
	cfg     *config.Config
	mu      sync.Mutex
	next    netip.Addr
	used    map[netip.Addr]bool
	groups  map[string]*cast
	control map[string]*net.UDPConn
}

type cast struct {
	key     string
	addr    netip.Addr
	sender  *session
	members map[*session]bool
	stop    context.CancelFunc
	done    chan struct{}
}

// NewMulticast 每个服务进程使用独立的地址池，避免不同实例共享端口和流名。
func NewMulticast(cfg *config.Config) *Multicast {
	return &Multicast{cfg: cfg, used: make(map[netip.Addr]bool), groups: make(map[string]*cast), control: make(map[string]*net.UDPConn)}
}

// allocate 在锁内从上次的位置继续查找，配置变更后只在新的 IPv4 组播范围内分配。
func (m *Multicast) allocate(low, high string) netip.Addr {
	a, err := netip.ParseAddr(low)
	b, err2 := netip.ParseAddr(high)
	if err != nil || err2 != nil || !a.Is4() || !b.Is4() || !a.IsMulticast() || !b.IsMulticast() || b.Less(a) {
		return netip.Addr{}
	}
	for range groupAttempts {
		if m.next.Less(a) || b.Less(m.next) {
			m.next = a
		}
		ip := m.next
		m.next = ip.Next()
		if !m.used[ip] {
			return ip
		}
	}
	return netip.Addr{}
}

// setupGroup 在 SETUP 阶段开始转发，响应使用实际绑定端口和发送方的 SSRC。
func (s *session) setupGroup(r *rtsp.Request, tr *transport) error {
	m := s.srv.cfg.Multicast
	if s.publisher || m == nil {
		return s.reply(r, "461 Unsupported transport", nil, "")
	}
	local := s.conn.LocalAddr().(*net.TCPAddr).IP
	m.mu.Lock()
	value, err := m.join(s, tr, local)
	m.mu.Unlock()
	if err != nil {
		s.srv.log.Warn("组播协商失败", "err", err)
		return s.reject(r, "406 Not Acceptable", "")
	}
	tr.ready = true
	return s.ok(r, headers{{"Transport", value}})
}

// join 在池锁内完成同流复用和端口协商。轨道数通常为一到两条，第二个用户沿用首个打包器。
func (m *Multicast) join(s *session, tr *transport, local net.IP) (string, error) {
	snap := m.cfg.Snapshot()
	key := local.String() + "/" + s.info.ShortURL()
	g := m.groups[key]
	if g == nil {
		addr := m.allocate(snap.Get("multicast.addrMin"), snap.Get("multicast.addrMax"))
		if !addr.IsValid() {
			return "", errors.New("没有可用的组播地址")
		}
		var err error
		g, err = newCast(s, local, addr, snap.Int("multicast.udpTTL"))
		if err != nil {
			return "", err
		}
		g.key = key
		m.groups[key] = g
		m.used[addr] = true
		ctx, cancel := context.WithCancel(context.Background())
		g.stop = cancel
		go m.run(ctx, g)
	}
	s.group = g
	g.members[s] = true
	return m.groupTransport(g, tr, local, snap.Int("multicast.udpTTL"))
}

// groupTransport 使用发包轨道的实时 SSRC，复用时不依赖后续会话创建的独立打包器。
func (m *Multicast) groupTransport(g *cast, tr *transport, local net.IP, ttl int) (string, error) {
	kind := tr.desc.Type
	for i, out := range g.sender.tracks {
		if out.desc.Type != kind {
			continue
		}
		port := out.peer.Port
		rtcp, err := m.controlPort(local, i, port)
		if err != nil {
			return "", err
		}
		ssrc := g.sender.stream.ssrc[kind]
		if p := g.sender.stream.latest[kind].Load(); p != nil {
			ssrc = p.SSRC()
		}
		return fmt.Sprintf("RTP/AVP;multicast;destination=%s;source=%s;port=%d-%d;ttl=%d;ssrc=%08X", g.addr, local, port, rtcp, ttl, ssrc), nil
	}
	return "", errors.New("组播轨道不可用")
}

// controlPort 只有首次分配使用 RTP 端口加一。UDPServer.cpp 按本机地址和轨道号跨流保留端口。
func (m *Multicast) controlPort(ip net.IP, index, port int) (int, error) {
	key := fmt.Sprintf("%s/%d", ip, index)
	if c := m.control[key]; c != nil {
		return c.LocalAddr().(*net.UDPAddr).Port, nil
	}
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip, Port: port + 1})
	if err != nil {
		return 0, err
	}
	m.control[key] = c
	return port + 1, nil
}

// newCast 为每条音视频轨道创建独立发送端，复用现有 RTP 环或跨协议打包器。
func newCast(s *session, local net.IP, addr netip.Addr, ttl int) (*cast, error) {
	iface, err := localInterface(local)
	if err != nil {
		return nil, err
	}
	g := &cast{addr: addr, sender: &session{stream: s.stream, source: s.source}, members: make(map[*session]bool), done: make(chan struct{})}
	for _, desc := range s.stream.tracks {
		udp, err := newGroupSocket(local, iface, ttl)
		if err != nil {
			g.closeSockets()
			return nil, err
		}
		peer := &net.UDPAddr{IP: addr.AsSlice(), Port: udp.LocalAddr().(*net.UDPAddr).Port}
		g.sender.tracks = append(g.sender.tracks, &transport{desc: desc, ready: true, udp: udp, peer: peer})
	}
	return g, nil
}

// localInterface 按控制连接使用的地址匹配本机接口，不允许回退到其他网卡。开销和本机地址数成正比。
func localInterface(ip net.IP) (*net.Interface, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	for _, iface := range all {
		list, err := iface.Addrs()
		if err != nil {
			return nil, err
		}
		for _, addr := range list {
			if a, ok := addr.(*net.IPNet); ok && a.IP.Equal(ip) && ip.To4() != nil {
				return &iface, nil
			}
		}
	}
	return nil, errors.New("没有对应的 IPv4 组播接口")
}

// newGroupSocket 指定转发网卡和 TTL，和官方一样禁止组播回送；任一设置失败就关闭套接字。
func newGroupSocket(ip net.IP, iface *net.Interface, ttl int) (*net.UDPConn, error) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		return nil, err
	}
	pc := ipv4.NewPacketConn(c)
	if err := errors.Join(pc.SetMulticastInterface(iface), pc.SetMulticastTTL(ttl), pc.SetMulticastLoopback(false)); err != nil {
		_ = c.Close() // 尽力清理：网卡或 TTL 没设置成功
		return nil, err
	}
	return c, nil
}

// closeSockets 关闭这路流独占的音视频发送端，控制端口由池管理。
func (g *cast) closeSockets() {
	for _, tr := range g.sender.tracks {
		_ = tr.udp.Close() // 尽力清理：组播停止或初始化失败
	}
}

// run 一路流只读一次媒体环，源站断开时按观看人数线性通知连接退出。
func (m *Multicast) run(ctx context.Context, g *cast) {
	defer close(g.done)
	g.sender.sendLoop(ctx)
	g.closeSockets()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.groups[g.key] == g {
		delete(m.groups, g.key)
		delete(m.used, g.addr)
	}
	for s := range g.members {
		s.Close()
	}
}

// leave 最后一名观看者离开后停止发送，锁外等待释放，避免与发包协程互相等待。
func (m *Multicast) leave(s *session) {
	g := s.group
	m.mu.Lock()
	delete(g.members, s)
	last := len(g.members) == 0
	if last {
		g.stop()
		if m.groups[g.key] == g {
			delete(m.groups, g.key)
			delete(m.used, g.addr)
		}
	}
	m.mu.Unlock()
	if last {
		<-g.done
	}
}

// Close 在所有 RTSP 监听停止后回收共享的 RTCP 套接字，数量为本机接口数乘轨道数。
func (m *Multicast) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var err error
	for key, c := range m.control {
		err = errors.Join(err, c.Close())
		delete(m.control, key)
	}
	return err
}
