package rtmpmedia

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/traffic"
)

// Services 是登记表依赖的外部服务，各项都可以为空。HLS 为空时不生成切片。
// Hooks 为空时不做推流、播放鉴权，也不上报流量；
// Media 为空时这一路流不登记到全局媒体源表（getMediaList 看不到），主要给单元测试用。
type Services struct {
	DirectProxy func() bool // 每包只读这一个热配置，避免反复解析建流用的全部参数。
	Hooks       *hook.Client
	Media       *media.Registry
	HLS         media.OutputFactory
	HLSFMP4     media.OutputFactory
	MP4         media.OutputFactory // 供推流时自动录制和 API 动态开启录像共用。
}

// Registry 实现 rtmp.Handler 和 rtmp.FlowReporter：登记流、鉴权、续推、播放等待和流量上报，
// 是 MediaServer 的 RTMP 服务和媒体源之间的接缝。
//
// 锁的规则：Registry.mu 保护 sources、changed 和每路流上的登记状态（registered、owned、release、
// sock、peerClose、dead）；Stream.mu 保护流内部的媒体数据。已经持有 Stream.mu 的代码可以再拿 Registry.mu，
// 反过来不行。登记到全局媒体源表、注销和唤醒播放连接这几步会同步回调别人的代码，一律在释放锁之后做。
type Registry struct {
	pullID  uint64 // 由 mu 保护，为本服务的每次 RTMP 拉流连接分配唯一编号。
	mu      sync.Mutex
	sources map[string]*Stream // 只放已经登记（元数据和第一个媒体包都到了）的流
	changed chan struct{}      // 有流登记时关闭并换新，唤醒等流出现的播放连接
	cfg     func() Config
	svc     Services
}

// NewRegistry 用固定配置创建登记表，没有外部服务：配置里没写的续推时长和等流时长取默认值。
// 单元测试和不需要接 Hook、全局媒体源表的场景用它。
func NewRegistry(cfg Config) *Registry {
	if cfg.ContinuePushMS == 0 {
		cfg.ContinuePushMS = defaultContinuePushMS
	}
	if cfg.MaxStreamWait == 0 {
		cfg.MaxStreamWait = defaultMaxStreamWait
	}
	return NewServiceRegistry(func() Config { return cfg }, Services{})
}

// NewServiceRegistry 创建接了外部服务的登记表。cfg 每次新建流或等流时调用，所以配置热加载后立即对新推的流生效；
// 配置里的 0 就是 0（比如 continue_push_ms 为 0 表示断线后不保留），不会被换成默认值。
func NewServiceRegistry(cfg func() Config, svc Services) *Registry {
	return &Registry{
		sources: map[string]*Stream{},
		changed: make(chan struct{}),
		cfg:     cfg,
		svc:     svc,
	}
}

// streamKey 是流在表里的键。
func streamKey(info rtmp.MediaInfo) string {
	return info.Vhost + "/" + info.App + "/" + info.Stream
}

// Publish 实现 rtmp.Handler：先做推流鉴权，再取得写入权。
// 流已经登记（元数据和第一个媒体包到了）且还有人在推时拒绝；已登记但没人推（等待续推）的流直接接管；
// 还没登记的同名推流不算冲突，两边都拿到写入权，先登记的那一路生效，和官方版一致。
func (r *Registry) Publish(ctx context.Context, info rtmp.MediaInfo, peer rtmp.Peer) (rtmp.Publisher, error) {
	cfg := r.cfg()
	opt, err := r.authPublish(ctx, cfg, info, peer)
	if err != nil {
		return nil, err
	}
	return r.publish(info, peer, cfg, opt, "")
}

// PublishProxy 由已鉴权的管理接口创建拉流输出，不重复触发外部推流的 Hook。
func (r *Registry) PublishProxy(tuple media.MediaTuple, raw string, opt media.ProtocolOption, stop func()) (*Publisher, error) {
	return r.publish(rtmp.MediaInfo{MediaTuple: tuple, Schema: media.SchemaRTMP}, rtmp.Peer{Close: stop}, r.cfg(), opt, raw)
}

// publish 对拉流和推流共用同一把登记锁，避免两个来源抢占同一个流名。
func (r *Registry) publish(info rtmp.MediaInfo, peer rtmp.Peer, cfg Config, opt media.ProtocolOption, raw string) (*Publisher, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := streamKey(info)
	s := r.sources[key]
	taken := s != nil && s.owned
	if s == nil {
		taken = r.otherRTMPSource(info)
	}
	if taken || (s != nil && raw != "") {
		return nil, rtmp.ErrAlreadyPublishing
	}
	if s == nil {
		// 官方先按输入名检查发布权，只有转协议输出使用替换名。输出冲突留给首帧登记处理。
		output := info.MediaTuple
		if raw == "" && !cfg.DirectProxy && opt.StreamReplace != "" {
			output.Stream = opt.StreamReplace
		}
		s = newStream(r, output.ShortURL(), cfg)
		s.tuple, s.option, s.pullURL = info.MediaTuple, opt, raw
		if r.svc.Media != nil {
			s.mediaSrc = media.NewSource(media.SchemaRTMP, output, cfg.EnableVhost, nil)
			s.mediaSrc.SetOrigin(s)
			s.mediaSrc.SetAttachment(s) // FLV 播放端从全局媒体源取得这一路 RTMP 的元数据、配置帧和订阅。
			// 此时还没发布给其他协程，首个配置包就要进入这个源的累计值，续推沿用同一计数。
			s.counter = s.mediaSrc
			s.initOutputs()
		}
	} else if s.release != nil {
		s.release.Stop()
		s.release = nil
	}
	s.owned, s.sock, s.peerClose = true, sockInfo(peer), peer.Close
	return &Publisher{stream: s, continuePush: time.Duration(opt.ContinuePushMS) * time.Millisecond}, nil
}

// authPublish 向 Hook 做推流鉴权，返回这一路推流的转协议选项（配置里的 protocol.* 被 Hook 应答覆盖后的值）。
// 没接 Hook 客户端时（只有单元测试这样用）直接放行：续推时长取本登记表的配置，音频、补静音音频和 HLS 切片按 protocol 章节的默认值开着。
func (r *Registry) authPublish(ctx context.Context, cfg Config, info rtmp.MediaInfo, peer rtmp.Peer) (media.ProtocolOption, error) {
	if r.svc.Hooks == nil {
		return media.ProtocolOption{ContinuePushMS: uint32(max(cfg.ContinuePushMS, 0)), EnableAudio: true, AddMuteAudio: true, EnableHLS: true}, nil
	}
	return r.svc.Hooks.Publish(ctx, info, media.OriginRTMPPush, hook.SessionFrom(sockInfo(peer)))
}

// otherRTMPSource 判断全局媒体源表里是否已经有同名的 rtmp 流，而它不是 RTMP 推流产生的
// （比如别的协议推上来、转成了 rtmp 的流）：这种流不能被 RTMP 推流接管，官方版同样回复 Already publishing。
// 来源是 RTMP 推流的不算：那是本登记表刚注销、正在从全局表里撤掉的旧流，新连接可以立刻重推。
// 没接全局媒体源表时总是假。
func (r *Registry) otherRTMPSource(info rtmp.MediaInfo) bool {
	if r.svc.Media == nil {
		return false
	}
	src := r.svc.Media.Find(media.SchemaRTMP, info.Vhost, info.App, info.Stream)
	return src != nil && src.OriginType() != media.OriginRTMPPush
}

// AuthPlay 实现 rtmp.Handler：向 Hook 做播放鉴权，没接 Hook 客户端时放行。
func (r *Registry) AuthPlay(ctx context.Context, info rtmp.MediaInfo, peer rtmp.Peer) error {
	if r.svc.Hooks == nil {
		return nil
	}
	return r.svc.Hooks.Play(ctx, info, hook.SessionFrom(sockInfo(peer)))
}

// FindSource 实现 rtmp.Handler：流已经登记就直接返回；还没有就广播「流不存在」事件
// （on_stream_not_found 由它触发，订阅者可以去拉流或调用 Reject 放弃等待），然后最多等 general.maxStreamWaitMS，
// 等到流登记就返回，超时返回 rtmp.ErrStreamNotFound，连接结束（ctx 取消）返回取消原因。
func (r *Registry) FindSource(ctx context.Context, info rtmp.MediaInfo, peer rtmp.Peer) (rtmp.Source, error) {
	key := streamKey(info)
	if s := r.lookup(key); s != nil { // 流已经登记就直接返回，不用等
		return s, nil
	}
	wait, cancel := context.WithTimeout(ctx, r.cfg().MaxStreamWait)
	defer cancel()
	if reg := r.svc.Media; reg != nil && (reg.LoadVOD == nil || !reg.LoadVOD(info)) {
		reg.NotFound.Emit(media.NotFoundEvent{Info: info, Sock: sockInfo(peer), Reject: cancel})
	}
	for {
		s, changed := r.find(key)
		if s != nil {
			return s, nil
		}
		select {
		case <-changed:
		case <-wait.Done():
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, rtmp.ErrStreamNotFound
		}
	}
}

// lookup 返回已登记的流，没有时为 nil。
func (r *Registry) lookup(key string) *Stream {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sources[key]
}

// find 返回已登记的流（没有时为 nil），以及下一次有流登记时会被关闭的通道。
func (r *Registry) find(key string) (*Stream, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sources[key], r.changed
}

// FlowReport 实现 rtmp.FlowReporter：连接结束且流量达到阈值时，在后台发 on_flow_report。
// 放在后台是为了应答慢或挂起时不拖住连接的收尾。
func (r *Registry) FlowReport(report rtmp.FlowReport) {
	hooks := r.svc.Hooks
	if hooks == nil {
		return
	}
	session := hook.SessionFrom(sockInfo(report.Peer))
	// 每次请求的超时与重试间隔由 Hook 客户端控制，不能用会话的结束或额外的总时限截断。
	go hooks.FlowReport(context.Background(), report.Info, session, report.Bytes, uint64(report.Duration/time.Second), report.IsPlayer)
}

// register 让一路流对播放端可见、对同名推流算冲突；由流自己在元数据和媒体包都到齐时调用，调用方已持有 s.mu。
// 几路推流可以在谁都没登记时同时拿到同一个流名的写入权，所以登记时表里可能已经有别的活流：
// 这时先登记的留下，这一路被标成淘汰（不进表），它的下一次写入返回错误，推流连接随之断开，和官方版一致。
func (r *Registry) register(s *Stream) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s.registered || s.dead || s.lost.Load() {
		return
	}
	if other := r.sources[s.key]; other != nil && other != s {
		s.lost.Store(true)
		return
	}
	s.registered = true
	if s.pullURL == "" || s.option.EnableRTMP {
		r.sources[s.key] = s
	}
	s.announcePending.Store(true)
}

// HLSConflict 只记录切片输出的同名冲突。录制器回调仍持有解包锁，不能在这里直接关闭输出。
func (s *Stream) HLSConflict() {
	if s.Type() == media.OriginRTMPPush {
		s.lost.Store(true)
	}
}

// announce 在流刚登记之后由推流 goroutine 调用（此时不持有任何锁）：先登记到全局媒体源表，再唤醒等这一路流出现的播放连接，
// 这样播放连接拿到流的时候，getMediaList 已经能看到它。流没有刚登记过时什么也不做，所以每个包之后调用都很便宜。
func (r *Registry) announce(s *Stream) {
	if s.lost.Load() && s.Type() == media.OriginRTMPPush {
		r.drop(s)
		return
	}
	if s.outputReady.Load() {
		defer s.announceOutputs()
	}
	if !s.announcePending.CompareAndSwap(true, false) {
		return
	}
	r.publishMedia(s)
	r.mu.Lock()
	close(r.changed)
	r.changed = make(chan struct{})
	r.mu.Unlock()
}

// publishMedia 把一路刚登记的流登记到全局媒体源表。登记和流被关闭可能同时发生：
// 先登记，再回头确认流还活着，已经被关闭就把刚登记的注销掉，避免表里留下没人管的流。
func (r *Registry) publishMedia(s *Stream) {
	src := s.mediaSrc
	if src == nil || (s.pullURL != "" && !s.option.EnableRTMP) {
		return
	}
	if err := r.svc.Media.Register(src); err != nil {
		if !s.rejectPublishConflict(err) {
			slog.Warn("RTMP 流登记到媒体源表失败", "url", src.URL(), "err", err)
		}
		return
	}
	r.mu.Lock()
	alive := s.registered
	r.mu.Unlock()
	if !alive {
		r.svc.Media.Unregister(src)
	}
}

// rejectPublishConflict 按实际输出冲突回滚本次推流。先来的源可能已改名，后来的普通推流也要退出，不能进入续推等待。
// 两张登记表都按对象身份注销，同名的原有源和它的观众不受影响。调用时不能持有登记锁或解包锁。
func (s *Stream) rejectPublishConflict(err error) bool {
	if !errors.Is(err, media.ErrSourceExists) || s.mediaSrc.OriginType() != media.OriginRTMPPush {
		return false
	}
	s.lost.Store(true)
	s.reg.drop(s)
	return true
}

// drop 注销一路流：从登记表去掉、关闭它的 GOP 环、从全局媒体源表注销。可以重复调用。
func (r *Registry) drop(s *Stream) {
	r.mu.Lock()
	ms := r.dropLocked(s)
	r.mu.Unlock()
	r.finishDrop(s, ms)
}

// dropIfIdle 续推保留时间到了：流还没被新的推流连接接管才注销。
func (r *Registry) dropIfIdle(s *Stream) {
	r.mu.Lock()
	if s.owned {
		r.mu.Unlock()
		return
	}
	ms := r.dropLocked(s)
	r.mu.Unlock()
	r.finishDrop(s, ms)
}

// dropLocked 在登记表里把流标成已注销，返回它在全局媒体源表里的那一项（可能为空）；调用方须持有 r.mu，
// 并在释放锁之后调用 finishDrop 完成需要回调别人代码的收尾。
func (r *Registry) dropLocked(s *Stream) *media.Source {
	if r.sources[s.key] == s {
		delete(r.sources, s.key)
	}
	var ms *media.Source
	if s.registered {
		ms = s.mediaSrc
	}
	s.registered, s.dead = false, true
	s.announcePending.Store(false)
	if s.release != nil {
		s.release.Stop()
		s.release = nil
	}
	return ms
}

// finishDrop 做注销的后半段：关闭 GOP 环（播放连接随之结束），再从全局媒体源表注销。
func (r *Registry) finishDrop(s *Stream, ms *media.Source) {
	s.closeRing()
	s.closeOutputs()
	if ms != nil && r.svc.Media != nil {
		r.svc.Media.Unregister(ms)
	}
}

// OpenTraffic is used only for externally authenticated RTMP sessions, not internal transmuxing.
// OpenTraffic 按 RTMP 流标识关联会话统计。
func (r *Registry) OpenTraffic(info rtmp.MediaInfo) *traffic.Counter {
	return r.svc.Media.OpenTraffic(info)
}
