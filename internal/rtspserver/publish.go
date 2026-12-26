package rtspserver

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// publication 让原始包、各路输出和录制共用发布生命周期，续推时只替换接收连接。
type publication struct {
	current    atomic.Pointer[session]
	mux        atomic.Pointer[media.Muxer]
	mu         sync.Mutex
	timer      *time.Timer
	closed     bool
	readySink  *media.Sink
	registered bool // 所有收包协程退出后才读取，未发布的流不进入断线续推窗口。
}

// publish 直通时直接登记，重新封装时先收集轨道。只有登记成功的发布者才能创建同名输出。
func (s *session) publish() error {
	s.stream.remux = s.srv.cfg.Remux != nil && s.srv.cfg.Remux()
	p := &publication{}
	p.current.Store(s)
	s.stream.pub = p
	s.stream.packets = ring.New[*rtp.Packet](ring.DefaultMaxSize, ring.DefaultMaxGop, nil)
	s.source = media.NewSource(media.SchemaRTSP, s.info.MediaTuple, s.srv.cfg.EnableVhost, time.Now)
	s.source.SetOrigin(p)
	s.source.SetAttachment(s.stream)
	if s.stream.remux {
		return s.initRemux()
	}
	if err := s.srv.cfg.Media.Register(s.source); err != nil {
		return err
	}
	p.registered = true
	return p.initOutputs(s)
}

// initOutputs 只在首次发布时创建输出，续推复用原有轨道和录制状态。
func (p *publication) initOutputs(s *session) error {
	if s.srv.cfg.MuxerConfig == nil {
		return nil
	}
	cfg := s.srv.cfg.MuxerConfig()
	cfg.DirectReaders = s.source.ReaderCount
	ev := media.MuxerEvents{
		CloseSource: func() bool { return p.current.Load().source.Close(false) },
		NoneReader:  p.noneReader,
	}
	opt := s.option
	opt.EnableRTSP = false
	m := s.srv.cfg.Media.NewMuxer(s.info.MediaTuple, opt, s.srv.cfg.Outputs, cfg, ev)
	m.SetOrigin(p)
	p.mux.Store(m)
	// 转出轨道由 Sink 串行更新，接收器另存统计，避免 UDP 两轨并发查询时共享可变状态。
	for _, tr := range s.tracks {
		if tr.rec.track == nil {
			continue
		}
		track, err := tr.newTrack()
		if err != nil {
			return err
		}
		m.Sink().AddTrack(track)
	}
	if err := m.Sink().AddTrackCompleted(); err != nil {
		return err
	}
	m.OnReaderChanged(s.source, s.source.ReaderCount())
	return nil
}

// waiting 只在断线等待时允许再次发布，确保先拒绝抢占再解析新的 SDP。
func (p *publication) waiting() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.closed && p.timer != nil
}

// resume 和到期回调互斥，锁内只更换接收端，旧读者继续使用同一个原始包环。
func (p *publication) resume(s *session, src *media.Source, l *live) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.timer == nil || !p.timer.Stop() {
		return false
	}
	p.timer = nil
	s.source = src
	s.stream = l
	p.current.Store(s)
	return true
}

// release 在收包协程全部退出后执行，仅网络中断时按本次鉴权结果保留源。
func (p *publication) release(s *session) {
	p.mu.Lock()
	if p.registered && !p.closed && s.disconnected && s.recording && s.option.ContinuePushMS > 0 {
		p.timer = time.AfterFunc(time.Duration(s.option.ContinuePushMS)*time.Millisecond, func() { p.expire(s) })
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.mu.Unlock()
	p.finish(s)
}

// expire 到期或关服时只收回仍在等待的旧来源，不影响接管成功的新会话。
func (p *publication) expire(s *session) {
	p.mu.Lock()
	if p.timer == nil || p.current.Load() != s {
		p.mu.Unlock()
		return
	}
	p.timer.Stop()
	p.timer = nil
	p.closed = true
	p.mu.Unlock()
	p.finish(s)
}

// finish 先结束转出与录制，再释放原始流名，避免重推时旧输出仍占着同名流。
func (p *publication) finish(s *session) {
	if m := p.Muxer(); m != nil {
		m.Close()
	}
	if p.registered {
		s.source.Unregister()
	}
	s.stream.cache.flushTo(s.stream.packets)
	s.stream.packets.Close()
}

// Close 处理管理接口主动关流，正在接收时由会话退出路径完成回收。
func (p *publication) Close() bool {
	p.mu.Lock()
	s := p.current.Load()
	waiting := p.timer != nil
	p.closed = true
	p.mu.Unlock()
	if waiting {
		p.expire(s)
	} else {
		s.Close()
	}
	return true
}

// Close 在 TCP 服务关闭后收回这个监听器留下的待续推源，避免退出时漏掉末段录像。
func (srv *Server) Close() error {
	// 关服只遍历一次注册表，时间复杂度 O(流数量)。
	for _, src := range srv.cfg.Media.List(media.SchemaRTSP, "", "", "") {
		if l, ok := src.Attachment().(*live); ok && l.pub != nil {
			if s := l.pub.current.Load(); s.srv == srv {
				l.pub.expire(s)
			}
		}
	}
	return nil
}

// Type 区分原生直推和代理来源，供媒体接口与回调使用。
func (p *publication) Type() media.OriginType { return media.OriginRTSPPush }

// URL 返回最近一次授权通过的发布地址，保留参数。
func (p *publication) URL() string { return p.current.Load().base }

// Sock 取当前写入端的地址，使重连后的回调关联新连接。
func (p *publication) Sock() *media.SockInfo { return p.current.Load().Sock() }

// Tracks 只读接收器快照，避免轨道查询和解包互相阻塞。
func (p *publication) Tracks(ready bool) []media.Track { return p.current.Load().Tracks(ready) }

// Muxer 让媒体接口从任一出口取得同一路录制控制器。
func (p *publication) Muxer() *media.Muxer { return p.mux.Load() }

// IsRecording 回报实际创建的录制输出，避免只读配置产生误报。
func (p *publication) IsRecording(k media.RecordKind) bool {
	m := p.Muxer()
	return m != nil && (k == media.RecordHLS && m.IsRecording(media.OutputHLS) || k == media.RecordMP4 && m.IsRecording(media.OutputMP4))
}

// TotalReaders 汇总直通及各路转换的读者，未初始化时只统计原始流。
func (p *publication) TotalReaders() int {
	if m := p.Muxer(); m != nil {
		return m.TotalReaders()
	}
	return p.current.Load().source.ReaderCount()
}

// OnReaderChanged 把读者变更交给同一无人观看计时器，避免只看原生连接误关流。
func (p *publication) OnReaderChanged(src *media.Source, n int) {
	if m := p.Muxer(); m != nil {
		m.OnReaderChanged(src, n)
	}
}

// noneReader 先通知回调再按实时读者数尝试关流，避免回调期间有人接入。
func (p *publication) noneReader() {
	s := p.current.Load()
	if h := s.srv.cfg.Hooks; h != nil && h.StreamNoneReader(context.Background(), s.source, s.option.AutoClose) {
		s.source.Close(false)
	}
}
