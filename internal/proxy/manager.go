package proxy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/stat"
	"github.com/gowvp/go-zlmediakit/internal/traffic"
)

const (
	// 默认握手时限和重连间隔取自 PlayerBase 和 PlayerProxy。
	handshakeTimeout = 10 * time.Second
	retryMin         = 2 * time.Second
	retryStep        = 3 * time.Second
	retryMax         = time.Minute
)

var (
	// ErrStreamExists 和 ErrProxyNotFound 由接口层按官方错误码返回。
	ErrStreamExists  = errors.New("This stream already exists")
	ErrProxyNotFound = errors.New("can not find the stream proxy")
)

// Options 同时保留上游连接参数和本地输出选项，重连时仅把已保留的输出传给本轮工厂。
type Options struct {
	media.MediaTuple
	URL                 string
	RetryCount, RTPType int
	Timeout             time.Duration
	Protocol            media.ProtocolOption
	Replay              Output
}

// Output 只有在媒体源登记完成后才返回非空来源，避免连接成功却没有媒体。
type Output interface {
	MediaSink
	Source() *media.Source
}

// Factory 由进程入口连接各协议实现，代理包无需依赖具体客户端。
type Factory func(Options, func()) (Puller, Output, error)

// Manager 按流名保留一个代理，网络操作和媒体注销都在表锁外执行。
type Manager struct {
	Traffic *traffic.Tracker
	Stats   *stat.Registry // 开始拉流前由入口绑定。
	mu      sync.Mutex
	entries map[string]*stream
	open    Factory
	closed  bool
}

type stream struct {
	opt     Options
	ctx     context.Context
	stop    context.CancelFunc
	done    chan struct{}
	first   chan error
	mu      sync.Mutex
	src     *media.Source
	held    *media.Source // 断线期间只查实时观看人数，不提供旧轨道、控制或流量。
	recv    *PushCounter
	since   time.Time
	elapsed time.Duration
	retries int
	status  string
	puller  Puller
	replay  Output // 只有拉流循环持有，等待重试时仍占用已登记的流名。

	// 本次 UDP 协商的 SDP 快照，不依赖本地媒体源是否已经登记。
	udpTracks []media.TrackInfo
}

// NewManager 每个服务单独持有代理表，测试可注入可控的输入和输出。
func NewManager(open Factory) *Manager { return &Manager{entries: map[string]*stream{}, open: open} }

// AddStreamProxy 先占用流名再等待首个真实结果，其他请求可同时查询和取消。
func (m *Manager) AddStreamProxy(opt Options, force bool) (string, error) {
	key := opt.ShortURL()
	m.mu.Lock()
	if m.closed || m.open == nil {
		m.mu.Unlock()
		return "", errors.New("proxy unavailable")
	}
	if m.entries[key] != nil {
		m.mu.Unlock()
		return "", ErrStreamExists
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &stream{opt: opt, ctx: ctx, stop: cancel, done: make(chan struct{}), first: make(chan error, 1), status: "connecting"}
	m.entries[key] = p
	m.mu.Unlock()
	first := p.first
	go m.run(p, force)
	if err := <-first; err != nil {
		return "", err
	}
	return key, nil
}

// DelStreamProxy 等待输出注销后再回包，防止立即重加时误用旧流。
func (m *Manager) DelStreamProxy(key string) bool {
	m.mu.Lock()
	p := m.entries[key]
	if p == nil || p.ctx.Err() != nil {
		m.mu.Unlock()
		return false
	}
	p.stop()
	m.mu.Unlock()
	<-p.done
	return true
}

// Close 同时取消所有连接，然后逐个等待释放，耗时与代理数成正比。
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	pending := make([]*stream, 0, len(m.entries))
	for _, p := range m.entries {
		p.stop()
		pending = append(pending, p)
	}
	m.mu.Unlock()
	for _, p := range pending {
		<-p.done
	}
}

// run 只把第一次尝试交给添加请求，成功后的断开按连续失败次数递增重试间隔。
// 允许超长：重试退出与延迟清理共用代理状态，放在一起核对每条退出路径都会先释放输出再通知删除请求。
func (m *Manager) run(p *stream, force bool) {
	var result error
	defer func() {
		p.stop()
		if p.replay != nil {
			if err := p.replay.Close(); err != nil {
				slog.Warn("重试结束后关闭代理输出失败", "stream", p.opt.Stream, "err", err)
			}
		}
		m.mu.Lock()
		delete(m.entries, p.opt.ShortURL())
		m.mu.Unlock()
		close(p.done)
		p.finish(result)
	}()
	for failed := 0; ; failed++ {
		played, err := m.attempt(p)
		if p.ctx.Err() != nil {
			result = p.ctx.Err()
			return
		}
		if played {
			failed = 0
		}
		p.disconnected(played, err)
		if !force && p.first != nil {
			result = err
			return
		}
		p.finish(nil)
		if p.opt.RetryCount >= 0 && failed >= p.opt.RetryCount {
			return
		}
		delay := max(retryMin, min(time.Duration(failed)*retryStep, retryMax))
		select {
		case <-p.ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// finish 每个代理只回复一次，播放确认和断线清理通过同一把锁协调。
func (p *stream) finish(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.first != nil {
		p.first <- err
		p.first = nil
	}
}

// attempt 为每次握手单独计时，超时取消拉流，播放成功后不再受握手时限影响。
func (m *Manager) attempt(p *stream) (bool, error) {
	if p.opt.Timeout < 0 {
		return false, playTimeout(p.opt.URL)
	}
	opt := p.opt
	opt.Replay = p.replay
	puller, out, err := m.open(opt, p.stop)
	if err != nil {
		return false, playError(err)
	}
	p.replay = nil
	ctx, cancel := context.WithCancelCause(p.ctx)
	defer cancel(nil)
	timeout := p.opt.Timeout
	if timeout == 0 {
		timeout = handshakeTimeout
	}
	p.mu.Lock()
	p.puller = puller
	p.mu.Unlock()
	sink := &proxySink{Output: out, p: p, stats: m.Stats, traffic: m.Traffic.Open(traffic.Key{Vhost: opt.Vhost, App: opt.App, Stream: opt.Stream})}
	sink.timer = time.AfterFunc(timeout, func() { cancel(playTimeout(p.opt.URL)) })
	err = puller.Run(ctx, sink)
	sink.timer.Stop()
	err = errors.Join(err, sink.Close())
	if ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	return sink.played, playError(err)
}

// playTimeout 使用播放器自身的协议名，安全连接和普通连接共用相同的超时文字。
func playTimeout(raw string) error {
	scheme, _, _ := strings.Cut(raw, ":")
	switch strings.ToLower(scheme) {
	case "rtmp", "rtmps":
		return errors.New("play rtmp timeout")
	case "rtsp", "rtsps":
		return errors.New("play rtsp timeout")
	default:
		return errors.New("play timeout")
	}
}

// playError 去掉平台和拨号地址前缀，使常见连接错误在各平台返回同一文字。
func playError(err error) error {
	var dns *net.DNSError
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return errors.New("connection refused")
	case errors.As(err, &dns):
		return errors.New("resource temporarily unavailable")
	case err == nil, errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET):
		return errors.New("end of file")
	default:
		return err
	}
}

// disconnected 只累计成功播放的时间和断流次数，初次连接失败不计入重拉。
func (p *stream) disconnected(played bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.replay == nil {
		p.held = nil
	} else if p.src != nil {
		p.held = p.src
	}
	// 无包断开后等待重试时，官方查询仍保留这次协商的零帧轨道。
	if p.src != nil || !played {
		p.udpTracks = nil
	}
	p.src = nil
	p.recv = nil
	p.puller = nil
	p.status = "play failed: " + err.Error()
	if played {
		p.status = "play shutdown: " + err.Error()
		p.elapsed += time.Since(p.since)
		p.retries++
	}
}

// GetProxyInfo 在表锁外读取轨道信息，以免阻塞其他流的管理。
func (m *Manager) GetProxyInfo(key string) (map[string]any, bool) {
	m.mu.Lock()
	p := m.entries[key]
	m.mu.Unlock()
	if p == nil {
		return nil, false
	}
	return p.info(), true
}

// ListStreamProxy 按键排序后输出快照，指定键时只返回该项，排序复杂度为 O(n log n)。
func (m *Manager) ListStreamProxy(key string) ([]map[string]any, error) {
	m.mu.Lock()
	entries := make([]*stream, 0, len(m.entries))
	for k, p := range m.entries {
		if key == "" || key == k {
			entries = append(entries, p)
		}
	}
	m.mu.Unlock()
	if key != "" && len(entries) == 0 {
		return nil, errors.New("key not found: " + key)
	}
	slices.SortFunc(entries, func(a, b *stream) int { return strings.Compare(a.opt.ShortURL(), b.opt.ShortURL()) })
	list := make([]map[string]any, 0, len(entries))
	for _, p := range entries {
		info := p.info()
		info["key"] = p.opt.ShortURL()
		list = append(list, info)
	}
	return list, nil
}

// info 从本次上游连接读取流量，未接入连接计数的协议沿用媒体源统计。
func (p *stream) info() map[string]any {
	p.mu.Lock()
	src, elapsed, retries, status := p.src, p.elapsed, p.retries, p.status
	// 官方 PlayerProxy 的数字状态在首次成功后一直为 0，连接是否中断由 status_str 表示。
	played, held := !p.since.IsZero(), p.held
	recv, udpTracks := p.recv, p.udpTracks
	if status == "playing" {
		elapsed += time.Since(p.since)
	}
	p.mu.Unlock()
	opt := p.opt
	info := map[string]any{
		"url": opt.URL, "liveSecs": int(elapsed / time.Second), "rePullCount": retries,
		"src":    map[string]any{"app": opt.App, "stream": opt.Stream, "params": "", "vhost": opt.Vhost},
		"status": 1, "status_str": status, "bytesSpeed": 0, "totalBytes": 0, "totalReaderCount": 0, "tracks": []any{},
	}
	if played {
		info["status"] = 0
	}
	if src != nil && udpTracks != nil {
		info["bytesSpeed"], info["totalBytes"] = src.BytesSpeed(media.TrackInvalid), src.TotalBytes(media.TrackInvalid)
		info["totalReaderCount"] = src.TotalReaderCount()
	} else if src != nil {
		data := src.JSON(false)
		for _, key := range []string{"bytesSpeed", "totalBytes", "totalReaderCount", "tracks"} {
			info[key] = data[key]
		}
	} else if held != nil {
		info["totalReaderCount"] = held.TotalReaderCount()
	}
	if udpTracks != nil {
		info["tracks"] = udpTrackJSON(udpTracks, src)
	}
	if recv != nil {
		info["bytesSpeed"], info["totalBytes"] = recv.snapshot()
	}
	return info
}

// udpTrackJSON 按上游 SDP 的顺序取实收帧统计，不能把本地补的静音轨道算在拉流端。
// 用编码索引匹配轨道，开销与输入和输出的轨道数之和成正比。
func udpTrackJSON(tracks []media.TrackInfo, src *media.Source) []any {
	live := make(map[media.CodecID]media.TrackInfo)
	if src != nil {
		for _, track := range src.Tracks(false) {
			live[track.Codec()] = track.Info()
		}
	}
	items := make([]any, 0, len(tracks))
	for _, tr := range tracks {
		if current, ok := live[tr.CodecID]; ok {
			tr = current
		}
		items = append(items, media.TrackJSON(tr))
	}
	return items
}

// Player 返回实际使用的客户端，连接信息查询不应维护另一张可能过期的代理表。
func (m *Manager) Player(key string) (Puller, bool) {
	m.mu.Lock()
	p := m.entries[key]
	m.mu.Unlock()
	if p == nil {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.puller, true
}
