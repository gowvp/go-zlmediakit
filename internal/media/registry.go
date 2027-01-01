package media

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/events"
	"github.com/gowvp/go-zlmediakit/internal/stat"
	"github.com/gowvp/go-zlmediakit/internal/traffic"
)

// 协议（schema）名，和官方一致。
const (
	SchemaRTMP    = "rtmp"
	SchemaRTSP    = "rtsp"
	SchemaTS      = "ts"
	SchemaFMP4    = "fmp4"
	SchemaHLS     = "hls"
	SchemaHLSFMP4 = "hls.fmp4"
)

// findOrder 是不指定协议查找时尝试的顺序，和官方一致。
var findOrder = []string{SchemaRTMP, SchemaRTSP, SchemaTS, SchemaFMP4, SchemaHLS, SchemaHLSFMP4}

// ErrSourceExists 表示同名的流（同协议、同 vhost、app、stream）已经被另一个对象注册。
var ErrSourceExists = errors.New("media source already existed")

// RegistryConfig 是注册表用到的配置：是否启用虚拟主机，以及先播后推时最长等多久。
type RegistryConfig struct {
	EnableVhost   bool
	MaxStreamWait time.Duration
}

// RegistryConfigFrom 从配置快照里读出注册表配置（general.enableVhost、general.maxStreamWaitMS）。
func RegistryConfigFrom(snap *config.Snapshot) RegistryConfig {
	return RegistryConfig{
		EnableVhost:   snap.Bool("general.enableVhost"),
		MaxStreamWait: snap.Duration("general.maxStreamWaitMS", time.Millisecond),
	}
}

// ChangedEvent 是流注册或注销的事件，对应官方的 kBroadcastMediaChanged（Hook on_stream_changed 的来源）。
type ChangedEvent struct {
	Regist bool
	Source *Source
}

// NotFoundEvent 是「播放的流不存在」事件，对应官方的 kBroadcastNotFoundStream（Hook on_stream_not_found 的来源）。
// 订阅者可以在 MaxStreamWait 内去拉流或让别的东西推流；调用 Reject 表示放弃，等待者立刻得到「不存在」。
type NotFoundEvent struct {
	Info   MediaInfo
	Sock   *SockInfo
	Reject func()
}

// Registry 是所有流的注册表：按协议、虚拟主机、应用名、流 ID 四层键存放。并发安全。
type Registry struct {
	Traffic *traffic.Gate  // 按真实推拉连接统计方向字节。
	Stats   *stat.Registry // 在开始收流前接入进程计数表。
	cfg     func() RegistryConfig

	mu sync.RWMutex
	m  map[string]map[string]map[string]map[string]*Source

	// LoadVOD 由入口在开始监听前设置，文件命中时直接等待本地登记，避免同时回源。
	LoadVOD func(MediaInfo) bool

	// Changed 在流注册、注销成功后同步发布，发布时不持有注册表的锁。
	Changed events.Bus[ChangedEvent]
	// NotFound 在先播后推等待开始时发布。
	NotFound events.Bus[NotFoundEvent]
}

// NewRegistry 创建注册表。cfg 每次用到时调用，所以配置重载后立即生效；为 nil 时用默认配置（关闭虚拟主机、不等待）。
func NewRegistry(cfg func() RegistryConfig) *Registry {
	if cfg == nil {
		cfg = func() RegistryConfig { return RegistryConfig{} }
	}
	return &Registry{Traffic: &traffic.Gate{}, cfg: cfg, m: map[string]map[string]map[string]map[string]*Source{}}
}

// Register 注册一路流并发布注册事件。同一个对象重复注册什么也不做、返回 nil；
// 同名的另一个对象已经注册时返回 ErrSourceExists。
func (r *Registry) Register(src *Source) error {
	t := src.tuple
	r.mu.Lock()
	apps := r.ensure(src.schema, t.Vhost, t.App)
	if cur := apps[t.Stream]; cur != nil {
		r.mu.Unlock()
		if cur == src {
			return nil
		}
		return fmt.Errorf("%w: %s", ErrSourceExists, src.URL())
	}
	apps[t.Stream] = src
	src.setRegistry(r)
	r.mu.Unlock()
	r.emit(true, src)
	return nil
}

// ensure 取出 schema/vhost/app 下的流表，路径上缺的层会创建；调用方持有写锁。
func (r *Registry) ensure(schema, vhost, app string) map[string]*Source {
	vh := r.m[schema]
	if vh == nil {
		vh = map[string]map[string]map[string]*Source{}
		r.m[schema] = vh
	}
	ap := vh[vhost]
	if ap == nil {
		ap = map[string]map[string]*Source{}
		vh[vhost] = ap
	}
	st := ap[app]
	if st == nil {
		st = map[string]*Source{}
		ap[app] = st
	}
	return st
}

// Unregister 注销一路流：只有注册表里登记的正是这个对象时才注销（不会误删同名的新流），
// 注销成功才发布事件并返回 true。重复注销返回 false。
func (r *Registry) Unregister(src *Source) bool {
	t := src.tuple
	r.mu.Lock()
	st := r.m[src.schema][t.Vhost][t.App]
	if st[t.Stream] != src {
		r.mu.Unlock()
		return false
	}
	delete(st, t.Stream)
	r.prune(src.schema, t.Vhost, t.App)
	src.setRegistry(nil)
	r.mu.Unlock()
	r.emit(false, src)
	return true
}

// prune 把变空的 app、vhost、schema 层删掉，避免注册表里留空壳；调用方持有写锁。
func (r *Registry) prune(schema, vhost, app string) {
	if len(r.m[schema][vhost][app]) > 0 {
		return
	}
	delete(r.m[schema][vhost], app)
	if len(r.m[schema][vhost]) == 0 {
		delete(r.m[schema], vhost)
	}
	if len(r.m[schema]) == 0 {
		delete(r.m, schema)
	}
}

// emit 先通知来源（如果它关心），再发布全局事件。
func (r *Registry) emit(regist bool, src *Source) {
	if o, ok := src.getOrigin().(RegistObserver); ok {
		o.OnRegist(src, regist)
	}
	r.Changed.Emit(ChangedEvent{Regist: regist, Source: src})
}

// normVhost 在 vhost 为空或关闭虚拟主机时换成默认虚拟主机。
func (r *Registry) normVhost(vhost string) string {
	if vhost == "" || !r.cfg().EnableVhost {
		return DefaultVhost
	}
	return vhost
}

// Find 精确查找一路流。app 或 stream 为空时直接返回 nil（那是遍历，不是查找）；vhost 为空或关闭虚拟主机时用默认值。
func (r *Registry) Find(schema, vhost, app, stream string) *Source {
	if app == "" || stream == "" {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.m[schema][r.normVhost(vhost)][app][stream]
}

// FindAny 不指定协议查找：按 rtmp、rtsp、ts、fmp4、hls、hls.fmp4 的顺序返回第一个找到的。
func (r *Registry) FindAny(vhost, app, stream string) *Source {
	for _, schema := range findOrder {
		if src := r.Find(schema, vhost, app, stream); src != nil {
			return src
		}
	}
	return nil
}

// List 遍历符合条件的流，条件里的空串表示不限。这里的 vhost 不做默认值替换（遍历要能看到所有 vhost）。
// 结果按协议、vhost、app、stream 排序，保证输出稳定（官方版的顺序不确定）。
func (r *Registry) List(schema, vhost, app, stream string) []*Source {
	r.mu.RLock()
	var out []*Source
	for sc, vhosts := range r.m {
		for vh, apps := range vhosts {
			for ap, streams := range apps {
				for st, src := range streams {
					if match(schema, sc) && match(vhost, vh) && match(app, ap) && match(stream, st) {
						out = append(out, src)
					}
				}
			}
		}
	}
	r.mu.RUnlock()
	slices.SortFunc(out, compareSources)
	return out
}

// match 判断过滤条件是否命中：条件为空表示不限。
func match(want, got string) bool { return want == "" || want == got }

// compareSources 按协议、vhost、app、stream 的顺序比较两路流。
func compareSources(a, b *Source) int {
	return strings.Compare(a.schema+"\x00"+a.tuple.ShortURL(), b.schema+"\x00"+b.tuple.ShortURL())
}

// ForEach 对每一路符合条件的流调用 fn。先取快照再调用，所以 fn 里可以安全地注册和注销。
func (r *Registry) ForEach(fn func(*Source), schema, vhost, app, stream string) {
	for _, src := range r.List(schema, vhost, app, stream) {
		fn(src)
	}
}

// FindWait 先播后推：流已经存在就直接返回；不存在时发布 NotFound 事件，然后最多等 MaxStreamWait，
// 等到同一路流（同协议、同 vhost、app、stream）注册就返回它。超时、ctx 取消或订阅者调用 Reject 时返回 nil。
// 先订阅注册事件、再查一次，所以不会漏掉查找和订阅之间注册的流。
func (r *Registry) FindWait(ctx context.Context, info MediaInfo, sock *SockInfo) *Source {
	if src := r.Find(info.Schema, info.Vhost, info.App, info.Stream); src != nil {
		return src
	}
	ctx, cancel := context.WithTimeout(ctx, r.cfg().MaxStreamWait)
	defer cancel()
	registered := make(chan struct{}, 1)
	unsub := r.Changed.Subscribe(func(e ChangedEvent) {
		if e.Regist && e.Source.schema == info.Schema && e.Source.tuple.Vhost == r.normVhost(info.Vhost) &&
			e.Source.tuple.App == info.App && e.Source.tuple.Stream == info.Stream {
			select {
			case registered <- struct{}{}:
			default:
			}
		}
	})
	defer unsub()
	if src := r.Find(info.Schema, info.Vhost, info.App, info.Stream); src != nil {
		return src
	}
	if r.LoadVOD == nil || !r.LoadVOD(info) {
		r.NotFound.Emit(NotFoundEvent{Info: info, Sock: sock, Reject: cancel})
	}
	select {
	case <-registered:
		return r.Find(info.Schema, info.Vhost, info.App, info.Stream)
	case <-ctx.Done():
		return nil
	}
}

// OpenTraffic 仅在已启用的统计周期登记新媒体连接。
func (r *Registry) OpenTraffic(info MediaInfo) *traffic.Counter {
	if r == nil {
		return nil
	}
	return r.Traffic.Open(traffic.Key{Vhost: info.Vhost, App: info.App, Stream: info.Stream})
}
