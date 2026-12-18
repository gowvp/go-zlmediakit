package rtmp

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/version"
)

// 测试里用的媒体源登记表的固定取值。
const (
	// fakeContinuePush 是测试里异常断开后保留流等待续推的时长，和官方版 protocol.continue_push_ms 的默认值一致。
	fakeContinuePush = 15 * time.Second

	// metaTitleKey 是元数据里官方版补上的标题字段名。
	metaTitleKey = "title"
)

// fakeTitle 返回媒体源补进元数据的标题：和官方版一样带服务名，长度也一致，回放时报文长度才能对上。
func fakeTitle() string { return "Streamed by " + version.ServerName() }

// errNotObject 表示元数据既不是对象也不是 ECMA 数组：官方版此时会抛异常、断开推流连接。
var errNotObject = errors.New("fake: 元数据不是对象")

// fakeRegistry 是测试里用的 Handler：模拟媒体源的登记、接管和等待，
// 行为按官方版的外部表现实现，让协议层的回放不依赖真正的媒体源模块。
type fakeRegistry struct {
	mu      sync.Mutex
	sources map[string]*fakeSource // 已登记、播放端看得见的流
	changed chan struct{}          // 有流登记时关闭并换新，唤醒在等流出现的播放器
	maxWait time.Duration          // 播放等待流出现的最长时间，对应 general.maxStreamWaitMS
	hold    time.Duration          // 推流连接异常断开后保留流的时长
	hook    *hookModel             // 非空时 publish、play 先过它鉴权
}

// newFakeRegistry 创建登记表，maxWait 是播放等待流出现的最长时间。
func newFakeRegistry(maxWait time.Duration) *fakeRegistry {
	return &fakeRegistry{
		sources: map[string]*fakeSource{},
		changed: make(chan struct{}),
		maxWait: maxWait,
		hold:    fakeContinuePush,
	}
}

// fakeKey 是流在登记表里的键：虚拟主机、应用和流名。
func fakeKey(info MediaInfo) string { return info.Vhost + "/" + info.App + "/" + info.Stream }

// Publish 先鉴权，再找到或创建媒体源：已登记且还有人推的流拒绝，已登记但没人推的流（等待续推）直接接管。
func (r *fakeRegistry) Publish(ctx context.Context, info MediaInfo, _ Peer) (Publisher, error) {
	if r.hook != nil {
		if err := r.hook.check(ctx, "on_publish", info); err != nil {
			return nil, err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	src := r.sources[fakeKey(info)]
	if src == nil {
		src = &fakeSource{reg: r, key: fakeKey(info)}
	}
	if src.owned {
		return nil, ErrAlreadyPublishing
	}
	if src.release != nil {
		src.release.Stop()
		src.release = nil
	}
	src.owned = true
	return &fakePublisher{src: src}, nil
}

// AuthPlay 播放鉴权；没有配 Hook 时一律放行。
func (r *fakeRegistry) AuthPlay(ctx context.Context, info MediaInfo, _ Peer) error {
	if r.hook == nil {
		return nil
	}
	return r.hook.check(ctx, "on_play", info)
}

// FindSource 查找已登记的流，没有就等它出现，最多等 maxWait。
func (r *fakeRegistry) FindSource(ctx context.Context, info MediaInfo, _ Peer) (Source, error) {
	timer := time.NewTimer(r.maxWait)
	defer timer.Stop()
	for {
		r.mu.Lock()
		src, changed := r.sources[fakeKey(info)], r.changed
		r.mu.Unlock()
		if src != nil {
			return src, nil
		}
		select {
		case <-changed:
		case <-timer.C:
			return nil, ErrStreamNotFound
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// registerLocked 让一路流对播放端可见，并唤醒等待它的播放器；调用方持有 r.mu。
func (r *fakeRegistry) registerLocked(src *fakeSource) {
	if src.registered {
		return
	}
	src.registered = true
	r.sources[src.key] = src
	close(r.changed)
	r.changed = make(chan struct{})
}

// dropLocked 注销一路流并关闭它的缓存，正在播放的连接会因此收到流结束；调用方持有 r.mu。
func (r *fakeRegistry) dropLocked(src *fakeSource) {
	if r.sources[src.key] == src {
		delete(r.sources, src.key)
	}
	src.registered = false
	if src.rg != nil {
		src.rg.Close()
	}
}

// fakeSource 是一路流：元数据、编码配置帧和 GOP 缓存。除了登记表的锁保护的字段，没有别的状态。
type fakeSource struct {
	reg        *fakeRegistry
	key        string
	meta       any
	hasMeta    bool
	haveVideo  bool
	configs    []*Packet
	rg         *ring.Ring[*Packet]
	registered bool
	owned      bool
	release    *time.Timer
}

// MetaData 返回要发给新播放器的元数据。
func (s *fakeSource) MetaData() (any, bool) {
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	return s.meta, s.hasMeta
}

// ConfigFrames 按直通媒体源入队逆序回调配置帧。
func (s *fakeSource) ConfigFrames(fn func(*Packet)) {
	s.reg.mu.Lock()
	frames := append([]*Packet(nil), s.configs...)
	s.reg.mu.Unlock()
	for i := len(frames) - 1; i >= 0; i-- {
		fn(frames[i])
	}
}

// Subscribe 订阅这一路流。
func (s *fakeSource) Subscribe() Subscription {
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	return s.rg.Subscribe(ring.SubOptions{})
}

// fakePublisher 是推流连接拿到的写入权。
type fakePublisher struct {
	src *fakeSource
}

// SetMetaData 保存元数据并补上标题；缓存已经建立时重发元数据并登记，和官方版一致。
func (p *fakePublisher) SetMetaData(meta any) error {
	src := p.src
	src.reg.mu.Lock()
	defer src.reg.mu.Unlock()
	titled, err := withTitle(meta)
	if err != nil {
		return err
	}
	src.meta, src.hasMeta = titled, true
	if src.rg != nil {
		src.reg.registerLocked(src)
		payload := newAMFEncoder().encode("onMetaData", titled).bytes()
		src.rg.Write(&Packet{Type: TypeData, Stream: streamMedia, ChunkID: chunkRequestAfter, Payload: payload}, !src.haveVideo)
	}
	return nil
}

// newAMFEncoder 返回一个空的编码器。
func newAMFEncoder() *amfEncoder { return &amfEncoder{} }

// withTitle 复制一份元数据，标题字段不存在时补上；不是对象或 ECMA 数组时返回错误。
func withTitle(meta any) (any, error) {
	switch m := meta.(type) {
	case Object:
		out := Object{}
		copyInto(out, m)
		if _, ok := out[metaTitleKey]; !ok {
			out[metaTitleKey] = fakeTitle()
		}
		return out, nil
	case ECMAArray:
		out := ECMAArray{}
		copyInto(out, m)
		if _, ok := out[metaTitleKey]; !ok {
			out[metaTitleKey] = fakeTitle()
		}
		return out, nil
	}
	return nil, errNotObject
}

// copyInto 把 src 的全部键值复制到 dst。
func copyInto(dst, src map[string]any) {
	for k, v := range src {
		dst[k] = v
	}
}

// WritePacket 写入一个音视频包：配置帧先保存下来，缓存还没建立时就到此为止，已经建立（比如续推）时照常写进缓存发给在线的播放器；
// 第一个非配置包到来时建立缓存，有元数据就登记。
func (p *fakePublisher) WritePacket(pkt *Packet) error {
	src := p.src
	src.reg.mu.Lock()
	defer src.reg.mu.Unlock()
	if pkt.Type == TypeVideo {
		src.haveVideo = true
	}
	if pkt.IsConfigFrame() {
		src.addConfig(pkt)
		if src.rg == nil {
			return nil
		}
	}
	if src.rg == nil {
		src.rg = ring.New[*Packet](ring.DefaultMaxSize, ring.DefaultMaxGop, nil)
		if src.hasMeta {
			src.reg.registerLocked(src)
		}
	}
	src.rg.Write(pkt, !src.haveVideo || pkt.IsVideoKeyFrame())
	return nil
}

// addConfig 保存配置帧：同一类型后到的帧替换先到的，位置保持第一次出现的顺序。
func (s *fakeSource) addConfig(pkt *Packet) {
	for i, c := range s.configs {
		if c.Type == pkt.Type {
			s.configs[i] = pkt
			return
		}
	}
	s.configs = append(s.configs, pkt)
}

// ContinuePush 返回异常断开后保留流的时长。
func (p *fakePublisher) ContinuePush() time.Duration { return p.src.reg.hold }

// Stop 结束推流：hold 大于 0 时保留流让别的连接接管，到点没人接管就注销；否则立即注销。
func (p *fakePublisher) Stop(hold time.Duration) {
	src := p.src
	r := src.reg
	r.mu.Lock()
	defer r.mu.Unlock()
	src.owned = false
	if hold <= 0 {
		r.dropLocked(src)
		return
	}
	src.release = time.AfterFunc(hold, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if !src.owned {
			r.dropLocked(src)
		}
	})
}
