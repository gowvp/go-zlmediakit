package hls

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// schemaHLS 是 HLS 流在注册表里的协议名。
	schemaHLS = "hls"
	// playerTypeID 是 getMediaPlayerList 里 HLS 观看者的 typeid，和官方 SockInfoImp 的类名一致。
	playerTypeID = "mediakit::SockInfoImp"
)

// Media 是登记在注册表里的一路 hls 流：保存内存里的 m3u8 文本（HTTP 访问直接读它，不读磁盘），
// 记录通过 Cookie 观看的播放会话，并把来源、轨道、录制状态、观看人数等查询转给同一路流的 Muxer。
// 第一次写出 m3u8 索引（哪怕是空串）时才登记到注册表，所以 hls 流总是比其他协议晚出现。
type Media struct {
	rec *Recorder
	src *media.Source
	reg *media.Registry

	mu          sync.Mutex
	index, dash playlist
	players     []*Player
	registered  bool
	closed      bool
	// detached 表示所属输出正在收尾：Muxer 已经不再是它的监听者，收尾时才登记的流通知里没有轨道。
	detached atomic.Bool
}

// newMedia 创建 hls 流对象，此时还没有登记到注册表。
func newMedia(rec *Recorder, reg *media.Registry, tuple media.MediaTuple, enableVhost bool, clock func() time.Time) *Media {
	m := &Media{rec: rec, reg: reg, index: playlist{ready: make(chan struct{})}, dash: playlist{ready: make(chan struct{})}}
	schema := schemaHLS
	if rec.set.fmp4 {
		schema = media.SchemaHLSFMP4
	}
	m.src = media.NewSource(schema, tuple, enableVhost, clock)
	m.src.SetOrigin(&mediaOrigin{m: m})
	m.src.SetAttachment(m)
	return m
}

// Source 返回这路流在注册表里的对象。
func (m *Media) Source() *media.Source { return m.src }

// SetIndex 设置或清空内存里的 m3u8 文本。第一次调用时登记到注册表；文本不为空时唤醒等待索引的请求。
func (m *Media) SetIndex(text string) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	register := !m.registered
	m.registered = true
	m.index.set(text)
	m.mu.Unlock()
	if register {
		m.register()
	}
}

// register 把流登记到注册表。同名的 hls 流还在（上一路没注销完）时只记日志，之后的索引照常更新。
func (m *Media) register() {
	if err := m.reg.Register(m.src); err != nil {
		slog.Warn("登记 hls 流失败", "stream", m.src.URL(), "err", err)
	}
}

// playlist 保存一种索引及其独立的就绪信号，防止先写完的 m3u8 唤醒等待 MPD 的请求。
type playlist struct {
	text  string
	ready chan struct{}
}

// set 只在索引可读性变化时切换通知通道，避免每次片内刷新都分配新通道。调用方持有媒体锁。
func (p *playlist) set(text string) {
	if p.text == "" && text != "" {
		close(p.ready)
	}
	if p.text != "" && text == "" {
		p.ready = make(chan struct{})
	}
	p.text = text
}

// setDASH 发布或清空内存清单，媒体源仍由同一批分片的 m3u8 注册。
func (m *Media) setDASH(text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.closed {
		m.dash.set(text)
	}
}

// Index 返回当前内存里的 m3u8 文本，还没有生成时为空串。
func (m *Media) Index() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.index.text
}

// DASH 读取当前清单，已经找到流的播放器无需再查注册表。
func (m *Media) DASH() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dash.text
}

// WaitIndex 等待第一份 m3u8，客户端断开或关流时停止等待。
func (m *Media) WaitIndex(ctx context.Context) (string, bool) {
	return m.wait(ctx, &m.index)
}

// WaitDASH 等待第一份 MPD，避免首个切片刚生成就返回空文件。
func (m *Media) WaitDASH(ctx context.Context) (string, bool) {
	return m.wait(ctx, &m.dash)
}

// wait 只在拿快照时持锁，等待中不阻塞切片和关流。
func (m *Media) wait(ctx context.Context, p *playlist) (string, bool) {
	for {
		m.mu.Lock()
		text, ready, closed := p.text, p.ready, m.closed
		m.mu.Unlock()
		if text != "" {
			return text, true
		}
		if closed {
			return "", false
		}
		select {
		case <-ready:
		case <-ctx.Done():
			return "", false
		}
	}
}

// attach 把播放会话记进观看者列表；流已关闭时返回 false。
func (m *Media) attach(p *Player) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	m.players = append(m.players, p)
	return true
}

// detach 把播放会话从观看者列表里去掉。
func (m *Media) detach(p *Player) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := slices.Index(m.players, p); i >= 0 {
		m.players = slices.Delete(m.players, i, i+1)
	}
}

// Players 返回当前观看者，信息取自创建会话时记下的连接两端，不依赖连接是否还在。
func (m *Media) Players() []media.Player {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]media.Player, 0, len(m.players))
	for _, p := range m.players {
		out = append(out, media.Player{Sock: p.sock, TypeID: playerTypeID})
	}
	return out
}

// SavePath 返回这路流 m3u8 所在的保存根目录（转协议选项里的 hls_save_path 原值），HTTP 访问切片文件时用它定位磁盘。
// 原值为空时 HTTP 按 http.rootPath 找文件，而切片本身写在配置的 protocol.hls_save_path 下，和官方版一样。
func (m *Media) SavePath() string { return m.rec.savePath }

// close 注销这路流，唤醒等待索引的请求，并让所有观看会话知道流已经没了：之后它们结束时不再发流量统计。
func (m *Media) close() {
	m.mu.Lock()
	m.closed = true
	players := m.players
	m.players = nil
	registered := m.registered
	for _, p := range []*playlist{&m.index, &m.dash} {
		if p.text == "" {
			close(p.ready)
		}
		p.text = ""
	}
	m.mu.Unlock()
	for _, p := range players {
		p.sourceGone()
	}
	if registered {
		m.src.Unregister()
	}
}

// mediaOrigin 是 hls 流在注册表里的来源对象：身份和轨道等取自同一路流的真实来源，
// 观看人数的变化回报给输出（决定按需生成要不要开关）和 Muxer（汇总各协议人数）。
type mediaOrigin struct{ m *Media }

// upstream 返回这路流真实的来源，还没设置时为 nil。
func (o *mediaOrigin) upstream() media.Origin {
	if mx := o.m.rec.muxer.Load(); mx != nil {
		return mx.Origin()
	}
	return nil
}

// Type 返回来源类型，来源未知时是 unknown。
func (o *mediaOrigin) Type() media.OriginType {
	if up := o.upstream(); up != nil {
		return up.Type()
	}
	return media.OriginUnknown
}

// URL 返回来源地址，没有时返回空串（由流自己的地址补上）。
func (o *mediaOrigin) URL() string {
	if up := o.upstream(); up != nil {
		return up.URL()
	}
	return ""
}

// Sock 返回来源的连接信息。
func (o *mediaOrigin) Sock() *media.SockInfo {
	if up := o.upstream(); up != nil {
		return up.Sock()
	}
	return nil
}

// Close 关闭整路流（走真实来源）。
func (o *mediaOrigin) Close() bool {
	if up := o.upstream(); up != nil {
		return up.Close()
	}
	return false
}

// LossRate 返回真实来源的丢包率，没有统计时是 -1。
func (o *mediaOrigin) LossRate(t media.TrackType) float32 {
	if up, ok := o.upstream().(media.LossRater); ok {
		return up.LossRate(t)
	}
	return -1
}

// Tracks 返回这路流的轨道。
func (o *mediaOrigin) Tracks(ready bool) []media.Track {
	// 官方在输出析构时才写出第一份索引并登记，此时 hls 流已经没有监听者，轨道为空。
	if o.m.detached.Load() {
		return nil
	}
	// RTMP 解包会在 Sink 外更新轨道，读取时复用来源的轨道锁。
	if up, ok := o.upstream().(media.TrackProvider); ok && o.Type() == media.OriginRTMPPush {
		return up.Tracks(ready)
	}
	if mx := o.m.rec.muxer.Load(); mx != nil {
		return mx.Tracks(ready)
	}
	return nil
}

// Muxer 返回这路流背后的 Muxer，实现 media.MuxerProvider，录制的开关都落在它上面；还没建好时为 nil。
func (o *mediaOrigin) Muxer() *media.Muxer { return o.m.rec.muxer.Load() }

// IsRecording 返回某种录制是否在进行：HLS 切片是否在生成、MP4 是否在录。
func (o *mediaOrigin) IsRecording(kind media.RecordKind) bool {
	mx := o.m.rec.muxer.Load()
	if mx == nil {
		return false
	}
	if kind == media.RecordMP4 {
		return mx.IsRecording(media.OutputMP4)
	}
	return mx.IsRecording(media.OutputHLS)
}

// TotalReaders 返回各协议加起来的观看人数。
func (o *mediaOrigin) TotalReaders() int {
	if mx := o.m.rec.muxer.Load(); mx != nil {
		return mx.TotalReaders()
	}
	return o.m.src.ReaderCount()
}

// Players 返回当前通过 Cookie 观看的会话。
func (o *mediaOrigin) Players() []media.Player { return o.m.Players() }

// OnReaderChanged 在 hls 观看人数变化时调用：先让输出决定要不要继续生成，再通知 Muxer 重新统计总人数。
func (o *mediaOrigin) OnReaderChanged(_ *media.Source, size int) {
	o.m.rec.onReaderChanged(size)
}
