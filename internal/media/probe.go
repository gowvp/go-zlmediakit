package media

import (
	"context"
	"errors"
	"slices"
	"time"
	"weak"
)

// ErrNoProber 表示这路流的来源不支持抓帧探测。
var ErrNoProber = errors.New("media: origin does not support probing")

// Player 是正在观看某路流的一个会话，字段对应官方 getMediaPlayerList 每一项里的连接信息。
type Player struct {
	// Sock 是会话的连接信息。
	Sock SockInfo
	// TypeID 是会话类型名（官方版是 C++ 类名），原样输出到 typeid 字段。
	TypeID string
}

// PlayerLister 是能列出观看者的来源。观看者分散在各协议的输出里，由输出层汇总后通过这个接口提供。
type PlayerLister interface{ Players() []Player }

// FrameInfo 是抓帧探测收到的一帧的摘要，字段对应官方 addProbe 响应里每一项。
type FrameInfo struct {
	Codec       CodecID
	DTS, PTS    int64
	RecvStamp   int64 // 从探测开始算起收到这一帧的毫秒数
	FrameSize   uint32
	Index       int
	KeyFrame    bool
	ConfigFrame bool
}

// Prober 是支持抓帧探测的来源：收集 ms 毫秒内流过的帧，到时间或 ctx 取消时返回。
type Prober interface {
	Probe(ctx context.Context, ms uint32) ([]FrameInfo, error)
}

// AttachPlayer 把一个正在观看这一路输出的网络会话登记为观看者，返回注销函数。
// 观看者按协议登记在各自的输出上：RTSP 和 WebRTC 在 rtsp，HTTP-TS 在 ts，HTTP-fMP4 在 fmp4，
// RTMP 和 HTTP-FLV 在 rtmp，互不串到别的协议。注销函数可以重复调用，只有第一次有效。
func (s *Source) AttachPlayer(p Player) func() {
	entry := &p
	s.playersMu.Lock()
	s.players = append(s.players, entry)
	s.playersMu.Unlock()
	return func() {
		s.playersMu.Lock()
		defer s.playersMu.Unlock()
		s.players = slices.DeleteFunc(s.players, func(e *Player) bool { return e == entry })
	}
}

// Players 返回当前观看者：先是登记在这一路输出上的会话，再是来源自带的列表（HLS 的观看者由它提供）。
// 返回的是快照，调用方可以随意修改。没有任何观看者时返回 nil。
func (s *Source) Players() []Player {
	var out []Player
	s.playersMu.Lock()
	for _, e := range s.players {
		out = append(out, *e)
	}
	s.playersMu.Unlock()
	if o, ok := s.getOrigin().(PlayerLister); ok {
		out = append(out, o.Players()...)
	}
	return out
}

// Probe 优先使用来源自己的探测能力，真实推流通过共用的复用器观察原始帧。
func (s *Source) Probe(ctx context.Context, ms uint32) ([]FrameInfo, error) {
	if p, ok := s.getOrigin().(Prober); ok {
		return p.Probe(ctx, ms)
	}
	if m := s.muxer(); m != nil {
		return m.Probe(ctx, ms)
	}
	return nil, ErrNoProber
}

// frameProbe 只保存当前窗口的摘要，不引用帧数据，也不会增加观看人数。
type frameProbe struct {
	start  time.Time
	frames []FrameInfo
}

// Probe 和官方一样只保留最后一次探测的采样槽，每个请求到期时都清槽并返回自己的结果。
// 客户端取消时立即移除自己的采样。官方实测旧窗口到期仍会清槽，因此定时器只保留弱引用和完成信号。
func (m *Muxer) Probe(ctx context.Context, ms uint32) ([]FrameInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	p := &frameProbe{start: m.cfg.Clock()}
	m.probe = p
	m.mu.Unlock()
	done := make(chan struct{})
	ref := weak.Make(m)
	m.cfg.AfterFunc(time.Duration(ms)*time.Millisecond, func() {
		if mux := ref.Value(); mux != nil {
			mux.mu.Lock()
			mux.probe = nil
			mux.mu.Unlock()
		}
		close(done)
	})
	select {
	case <-done:
		return p.frames, nil
	case <-ctx.Done():
		m.mu.Lock()
		if m.probe == p {
			m.probe = nil
		}
		m.mu.Unlock()
		return nil, ctx.Err()
	}
}

// CollectProbeFrame 只采集摘要，允许直通来源把额外生成的静音帧送来探测，不重复分发给播放器。
func (m *Muxer) CollectProbeFrame(f Frame) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.probe
	if p == nil || m.closed {
		return
	}
	pts := f.PTS
	if pts == 0 {
		pts = f.DTS
	}
	p.frames = append(p.frames, FrameInfo{
		Codec: f.Codec, Index: f.TrackIndex(), DTS: int64(f.DTS), PTS: int64(pts),
		RecvStamp: m.cfg.Clock().Sub(p.start).Milliseconds(), FrameSize: uint32(len(f.Data)),
		KeyFrame: f.IsKey(), ConfigFrame: f.IsConfig(),
	})
}
