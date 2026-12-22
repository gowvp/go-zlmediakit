package proxy

import (
	"net"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/stat"
)

// proxySink 把拉流器的生命周期绑定到本次输出，关闭时防止重复注销。
type proxySink struct {
	stats *stat.Registry
	Output
	p     *stream
	timer *time.Timer
	ready bool
	once  sync.Once
	err   error
}

// WritePacket 先把数据交给真实媒体层，等流名已经可播放再唤醒添加请求。
func (s *proxySink) WritePacket(typ uint8, ts uint32, data []byte) error {
	if err := s.Output.WritePacket(typ, ts, data); err != nil {
		return err
	}
	if s.ready {
		return nil
	}
	src := s.Output.Source()
	if src == nil {
		return nil
	}
	if !s.timer.Stop() {
		return playTimeout(s.p.opt.URL)
	}
	s.ready = true
	p := s.p
	p.mu.Lock()
	p.held = nil
	p.src, p.since, p.status = src, time.Now(), "playing"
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
}

// TrackPull 给每次拨号分配独立计数器，非代理播放器不需要维护查询状态。
func TrackPull(sink MediaSink, conn net.Conn) net.Conn {
	s, ok := sink.(*proxySink)
	if !ok {
		return conn
	}
	c := &pullConn{Conn: netx.TrackClient(conn, s.stats)}
	s.p.mu.Lock()
	s.p.recv = &c.counter
	s.p.mu.Unlock()
	return c
}

// Read 在协议解包前累计实际读到的字节，包含控制报文和媒体包头。
func (c *pullConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.counter.Add(n)
	return n, err
}
