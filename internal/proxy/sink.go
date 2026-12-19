package proxy

import (
	"errors"
	"net"
	"sync"
	"time"
)

// seeker 由支持时间定位的协议实现，发不出请求时将错误交回控制端。
type seeker interface{ SeekTo(uint32) error }

// playback 按输出时间轴保存用户设置，断线重试时沿用暂停和速率。
type playback struct {
	paused  bool
	speed   float64
	last    uint32
	stamp   float64
	seeker  seeker
	pending *uint32
}

// proxySink 把拉流器的生命周期绑定到本次输出，关闭时防止重复注销。
type proxySink struct {
	Output
	p      *stream
	puller Puller
	timer  *time.Timer
	ready  bool
	once   sync.Once
	err    error
}

// WritePacket 先把数据交给真实媒体层，等流名已经可播放再唤醒添加请求。
func (s *proxySink) WritePacket(typ uint8, ts uint32, data []byte) error {
	if s.ready {
		var paused bool
		ts, paused = s.p.timestamp(ts)
		if paused {
			return nil
		}
	}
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
	p.src, p.since, p.status = src, time.Now(), "playing"
	p.control.last, p.control.stamp = ts, float64(ts)
	p.control.seeker, _ = s.puller.(seeker)
	seek, pos := p.control.seeker, p.control.pending
	p.control.pending = nil
	p.mu.Unlock()
	p.finish(nil)
	if seek != nil && pos != nil {
		go p.applyPending(seek, *pos)
	}
	return nil
}

// Close 协议正常退出和异常退出都释放本次发布权。
func (s *proxySink) Close() error { s.once.Do(func() { s.err = s.Output.Close() }); return s.err }

// timestamp 在原始时间轴上计算相对增量，倍速切换时保留此前的播放位置。
func (p *stream) timestamp(ts uint32) (uint32, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := &p.control
	delta := int32(ts - c.last)
	c.last = ts
	if c.paused {
		return 0, true
	}
	if c.speed == 0 {
		c.speed = 1
	}
	c.stamp += float64(delta) / c.speed
	return uint32(int64(c.stamp)), false
}

// applyPending 等媒体回调退出后再发起协议控制，避免在接收线程内等待自己。
func (p *stream) applyPending(s seeker, pos uint32) {
	if err := s.SeekTo(pos); err != nil {
		p.mu.Lock()
		if p.control.seeker == s {
			p.status = "seek failed: " + err.Error()
		}
		p.mu.Unlock()
	}
}

// Control 在同一把状态锁下修改播放设置，跨网络的跳转请求在释放锁后发送。
func (m *Manager) Control(key string, pause *bool, pos *uint32, speed *float64) error {
	m.mu.Lock()
	p := m.entries[key]
	m.mu.Unlock()
	if p == nil {
		return ErrProxyNotFound
	}
	p.mu.Lock()
	c := &p.control
	switch {
	case pause != nil:
		c.paused = *pause
	case speed != nil:
		if *speed <= 0 {
			p.mu.Unlock()
			return errors.New("invalid speed")
		}
		c.speed = *speed
	case pos != nil:
		if p.src == nil {
			c.pending = pos
			break
		}
		s := c.seeker
		p.mu.Unlock()
		if s == nil {
			return errors.New("seek not supported")
		}
		return s.SeekTo(*pos)
	}
	p.mu.Unlock()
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
	c := &pullConn{Conn: conn}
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
