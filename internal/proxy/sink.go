package proxy

import (
	"io"
	"net"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/stat"
	"github.com/gowvp/go-zlmediakit/internal/traffic"
)

// proxySink 把拉流器的生命周期绑定到本次输出，关闭时防止重复注销。
type proxySink struct {
	stats   *stat.Registry
	traffic *traffic.Counter
	Output
	p        *stream
	timer    *time.Timer
	played   bool // 已通知本次播放成功，UDP 在 PLAY 应答后就能成功。
	waitPlay bool
	ready    bool // 已经接上真实的媒体源。
	once     sync.Once
	err      error
}

// AwaitUDPPlay 让 UDP 拉流器接管本次播放确认，PLAY 被拒绝时抢先到达的 RTP 不能让添加成功。
// 拉流端在启用收包前取得回调，收到成功应答后与写包串行调用。
func (s *proxySink) AwaitUDPPlay() func([]media.TrackInfo) error {
	s.waitPlay = true
	return func(tracks []media.TrackInfo) error {
		if err := s.p.ctx.Err(); err != nil {
			return err
		}
		s.waitPlay = false
		return s.playing(s.Output.Source(), tracks)
	}
}

// WritePacket 将数据交给媒体层。未单独协商播放结果的协议仍在媒体源登记时才报告成功。
func (s *proxySink) WritePacket(typ uint8, ts uint32, data []byte) error {
	if err := s.Output.WritePacket(typ, ts, data); err != nil {
		return err
	}
	if s.ready || s.waitPlay {
		return nil
	}
	if src := s.Output.Source(); src != nil {
		return s.playing(src, nil)
	}
	return nil
}

// playing 只在首次确认播放时停止握手计时。首包迟到时只补媒体源，保留原来的开始时刻。
func (s *proxySink) playing(src *media.Source, tracks []media.TrackInfo) error {
	p := s.p
	if !s.played && !s.timer.Stop() {
		return playTimeout(p.opt.URL)
	}
	p.mu.Lock()
	if !s.played {
		s.played = true
		p.since, p.status, p.udpTracks = time.Now(), "playing", tracks
	}
	if src != nil {
		s.ready = true
		p.held, p.src = nil, src
	}
	p.mu.Unlock()
	p.finish(nil)
	return nil
}

// WantRTP 只在输出支持直通并且需要时为真，其余输出走转封装。
func (s *proxySink) WantRTP() bool {
	o, ok := s.Output.(RTPSink)
	return ok && o.WantRTP()
}

// SetSDP 把上游 SDP 转交给支持直通的输出。
func (s *proxySink) SetSDP(sdp string) error {
	if o, ok := s.Output.(RTPSink); ok {
		return o.SetSDP(sdp)
	}
	return nil
}

// WriteRTP 把上游 RTP 包转交给支持直通的输出。
func (s *proxySink) WriteRTP(p *rtp.Packet, key bool) {
	if o, ok := s.Output.(RTPSink); ok {
		o.WriteRTP(p, key)
	}
}

// Close 允许重试时把可复用的输出交还拉流循环，客户端和管理器重复关闭也只交接一次。
func (s *proxySink) Close() error {
	s.once.Do(func() {
		defer s.traffic.Close()
		if out, ok := s.Output.(interface{ Detach() bool }); ok && s.p.opt.RetryCount != 0 && s.p.ctx.Err() == nil && out.Detach() {
			s.p.replay = s.Output
			return
		}
		s.err = s.Output.Close()
	})
	return s.err
}

// Control 只操作当前连接。和官方播放器一样，离线或不支持该命令时保留原始画面和时间戳。
func (m *Manager) Control(key string, pause *bool, pos *uint32, speed *float64) error {
	player, ok := m.Player(key)
	if !ok {
		return ErrProxyNotFound
	}
	switch {
	case pause != nil:
		if p, ok := player.(interface{ Pause(bool) error }); ok {
			return p.Pause(*pause)
		}
	case pos != nil:
		if p, ok := player.(interface{ SeekTo(uint32) error }); ok {
			return p.SeekTo(*pos)
		}
	case speed != nil:
		if p, ok := player.(interface{ SetSpeed(float64) error }); ok {
			return p.SetSpeed(*speed)
		}
	}
	return nil
}

type pullConn struct {
	net.Conn
	counter PushCounter
	traffic *traffic.Counter
}

// TrackPull 给每次拨号分配独立计数器，非代理播放器不需要维护查询状态。
func TrackPull(sink MediaSink, conn net.Conn) net.Conn {
	s, ok := sink.(*proxySink)
	if !ok {
		return conn
	}
	c := &pullConn{Conn: netx.TrackClient(conn, s.stats), traffic: s.traffic}
	s.p.mu.Lock()
	s.p.recv = &c.counter
	s.p.mu.Unlock()
	return c
}

// Read 在协议解包前累计实际读到的字节，包含控制报文和媒体包头。
func (c *pullConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.counter.Add(n)
	c.traffic.In(n)
	return n, err
}

// CountPullBody 累计 HTTP 代理实际读取的响应体字节。
func CountPullBody(sink MediaSink, n int) {
	if s, ok := sink.(*proxySink); ok {
		s.traffic.In(n)
	}
}

type trafficReader struct {
	io.Reader
	sink MediaSink
}

// Read 代理原始读取并仅累计实际收到的数据。
func (r trafficReader) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	CountPullBody(r.sink, n)
	return n, err
}

// TrackPullBody 在启用时才包装 HTTP 响应体。
func TrackPullBody(sink MediaSink, r io.Reader) io.Reader {
	if s, ok := sink.(*proxySink); !ok || s.traffic == nil {
		return r
	}
	return trafficReader{r, sink}
}

// TrackPullUDP preserves UDP socket methods required by the RTSP client and counts read datagrams, without per-packet global locking.
type pullUDP struct {
	*net.UDPConn
	traffic *traffic.Counter
}

// ReadFrom 保留 UDP 读取语义并累计已收到的字节。
func (c pullUDP) ReadFrom(b []byte) (int, net.Addr, error) {
	n, addr, err := c.UDPConn.ReadFrom(b)
	c.traffic.In(n)
	return n, addr, err
}

// TrackPullUDP 在启用时才包装 UDP 字节计数。
func TrackPullUDP(sink MediaSink, pc net.PacketConn) net.PacketConn {
	s, ok := sink.(*proxySink)
	if !ok || s.traffic == nil {
		return pc
	}
	if udp, ok := pc.(*net.UDPConn); ok {
		return pullUDP{udp, s.traffic}
	}
	return pc
}
