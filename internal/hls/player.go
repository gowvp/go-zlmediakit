package hls

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/traffic"
)

// Player 是一个通过 Cookie 播放 HLS 的会话：记录谁在看、看了多久、用了多少流量。
// 它跟着 Cookie 存在，Cookie 过期或被删除时调用 Release 结束；没有连接对象，播放器每次请求都可能换连接。
// 第一次真正取到索引或切片时才算一个观看者（流的观看人数加一），这样按需生成能被触发。
type Player struct {
	env     *Env
	info    media.MediaInfo
	sock    media.SockInfo
	created time.Time

	mu      sync.Mutex
	lastUse time.Time
	bytes   uint64
	media   *Media
	added   bool
}

// NewPlayer 为一个播放会话创建统计对象。info 是请求地址解析出的流标识（协议已改成 hls、流名已去掉 /hls.m3u8），
// sock 是这条会话的连接两端，只在创建时取一份副本。
func NewPlayer(env *Env, info media.MediaInfo, sock media.SockInfo) *Player {
	now := env.now()
	return &Player{env: env, info: info, sock: sock, created: now, lastUse: now}
}

// SetMedia 记下这个会话在看的 hls 流。
func (p *Player) SetMedia(m *Media) {
	p.mu.Lock()
	p.media = m
	p.mu.Unlock()
}

// Media 返回这个会话在看的 hls 流；还没找到或流已经没了返回 nil。
func (p *Player) Media() *Media {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.media
}

// AddByteUsage 记一次流量（n 是这次响应的字节数）。已经找到流但还没算观看者时，先让它成为观看者；
// 同时刷新「最后一次使用」的时间，结束时用它算观看时长。
func (p *Player) AddByteUsage(n uint64) {
	p.addReader()
	p.mu.Lock()
	p.bytes += n
	p.lastUse = p.env.now()
	p.mu.Unlock()
}

// addReader 在已经找到流且还不是观看者时，把自己登记为观看者，并让流的观看人数加一。
func (p *Player) addReader() {
	p.mu.Lock()
	m := p.media
	if p.added || m == nil || !m.attach(p) {
		p.mu.Unlock()
		return
	}
	p.added = true
	p.mu.Unlock()
	m.src.AddReader()
}

// sourceGone 在流被注销时调用：之后结束时不再发流量统计，也不用再减观看人数。
func (p *Player) sourceGone() {
	p.mu.Lock()
	p.added = false
	p.media = nil
	p.mu.Unlock()
}

// Release 结束这个播放会话。真的当过观看者才会有后续动作：从观看者列表去掉、流的观看人数减一；
// 累计流量达到 general.flowThreshold（KB）时异步发 on_flow_report，观看时长取「最后一次使用 - 创建」的整秒数。
func (p *Player) Release() {
	p.mu.Lock()
	added, m, total := p.added, p.media, p.bytes
	duration := uint64(max(p.lastUse.Sub(p.created), 0) / time.Second)
	p.added = false
	p.media = nil
	p.mu.Unlock()
	if !added || m == nil {
		return
	}
	slog.Warn("HLS 播放器断开", "id", p.sock.Identifier, "peer", p.sock.PeerIP, "port", p.sock.PeerPort,
		"stream", p.info.ShortURL(), "seconds", duration)
	m.detach(p)
	p.reportFlow(total, duration)
	m.src.RemoveReader()
}

// reportFlow 在流量达到阈值时异步发 on_flow_report；回调同步等待响应，所以放在单独的 goroutine 里。
func (p *Player) reportFlow(total, duration uint64) {
	h := p.env.Hooks
	if h == nil || !h.FlowThresholdReached(total) {
		return
	}
	s := hook.SessionFrom(&p.sock)
	go h.FlowReport(context.Background(), p.info, s, total, duration, true)
}

// OpenTraffic binds one real HTTP HLS response to its stream, independent of cookie expiration.
func (p *Player) OpenTraffic() *traffic.Counter { return p.env.Registry.OpenTraffic(p.info) }
