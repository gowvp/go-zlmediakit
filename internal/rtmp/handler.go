package rtmp

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// MediaInfo 是流的标识（虚拟主机、应用、流 ID、参数等），沿用 internal/media 的定义：
// 地址解析规则只在那里实现一份，会话在同一个对象上先后解析 tcUrl 和流名。
type MediaInfo = media.MediaInfo

var (
	// ErrAlreadyPublishing 表示这一路流已经有别的连接在推：推流连接收到 NetStream.Publish.BadName 后被断开。
	ErrAlreadyPublishing = errors.New("rtmp: 流正在被推送")

	// ErrStreamNotFound 表示等待时间内没有出现要播放的流：播放连接收到 NetStream.Play.StreamNotFound 后被断开。
	ErrStreamNotFound = errors.New("rtmp: 没有这路流")
)

// Peer 是一个 RTMP 连接的对端信息，Handler 做鉴权和上报时需要它。
type Peer struct {
	ID     string   // 连接的唯一标识
	Remote net.Addr // 客户端地址
	Local  net.Addr // 本机地址

	// Close 让会话以“主动关闭”的方式结束（不触发断线续推），可以在任意 goroutine 里调用，媒体源被管理接口关闭时用它断开推流连接。
	Close func()
}

// Subscription 是播放器对一路流的订阅：先收到缓存的 GOP，再收到实时数据；通道被关闭表示这一路流结束了。
type Subscription = *ring.Subscriber[*Packet]

// Source 是播放端看到的一路流。
type Source interface {
	// MetaData 返回要发给新播放器的元数据（一个 AMF 值）；还没有元数据时 ok 为假。
	MetaData() (meta any, ok bool)

	// ConfigFrames 按应该发给播放器的顺序依次回调编码配置帧。
	ConfigFrames(fn func(*Packet))

	// Subscribe 订阅这一路流。
	Subscribe() Subscription
}

// PlaybackSnapshot 是冷转封装输出在同一时刻准备好的编码配置、元数据和实际订阅。
type PlaybackSnapshot struct {
	Metadata    any
	HasMetadata bool
	Config      []*Packet
	Sub         Subscription
}

// PlaybackPreparer 可选接口：有需要的冷输出先准备历史，再由会话在锁外发送头和媒体。
type PlaybackPreparer interface {
	PreparePlayback() (PlaybackSnapshot, bool)
}

// SessionSubscription 是真实 RTMP 播放会话使用的主动读取订阅，不改普通 Source 订阅。
type SessionSubscription = *ring.LazySubscriber[*Packet]

// SessionPlaybackSnapshot 在同一冷历史切点准备主动读取订阅和编码头。
type SessionPlaybackSnapshot struct {
	Metadata    any
	HasMetadata bool
	Config      []*Packet
	Sub         SessionSubscription
}

// SessionPlaybackSource 是可选的真实 RTMP 会话读取接口，外部来源仍沿用 Source。
type SessionPlaybackSource interface {
	SubscribeSessionPlayback() SessionSubscription
	PrepareSessionPlayback() (SessionPlaybackSnapshot, bool)
}

// Publisher 是推流端拿到的一路流的写入权。
type Publisher interface {
	// SetMetaData 设置这一路流的元数据；推流器没发元数据时由会话传入一份只有标题的默认元数据。
	// 元数据不是对象或 ECMA 数组时必须返回错误，会话会断开连接。
	SetMetaData(meta any) error

	// WritePacket 写入一个音视频包。媒体源拒绝这个包（官方版此处会抛异常，比如包头长度不够、
	// 编码和声明的不一致）时返回错误，会话会断开推流连接。
	WritePacket(p *Packet) error

	// ContinuePush 返回推流连接异常断开后保留这一路流等待续推的时长，0 表示不保留。
	ContinuePush() time.Duration

	// Stop 结束推流。hold 大于 0 时流继续保留这么长时间，期间别的连接可以接管推流；等于 0 时立即注销。
	Stop(hold time.Duration)
}

// Handler 是 RTMP 服务依赖的外部能力：鉴权、流的注册与查找。
// 三个方法都可能阻塞（比如等待 Hook 应答、等待流出现），服务会在单独的 goroutine 里调用它们，
// ctx 在连接结束时被取消。
type Handler interface {
	// Publish 在 publish 命令通过格式检查后调用：负责推流鉴权，并为这一路流找到或创建媒体源、取得写入权。
	// 返回的错误文字会原样作为 NetStream.Publish.BadAuth 的描述；返回 ErrAlreadyPublishing 时回复 BadName。
	Publish(ctx context.Context, info MediaInfo, peer Peer) (Publisher, error)

	// AuthPlay 在 play 命令之后、查找流之前调用：返回的错误文字会原样作为 NetStream.Play.BadAuth 的描述。
	AuthPlay(ctx context.Context, info MediaInfo, peer Peer) error

	// FindSource 查找要播放的流，必要时等待它出现；等待超时返回 ErrStreamNotFound。
	FindSource(ctx context.Context, info MediaInfo, peer Peer) (Source, error)
}

// FlowReport 是连接结束时的流量统计。
type FlowReport struct {
	Info     MediaInfo     // 这个连接最后使用的流标识
	Peer     Peer          // 对端信息
	Bytes    uint64        // 连接上收发的总字节数
	Duration time.Duration // 连接持续时间（向下取整到秒）
	IsPlayer bool          // 这个连接没有取得过推流权就算播放器
}

// FlowReporter 是 Handler 可以额外实现的接口：连接结束且收发总量达到阈值时收到流量统计。
type FlowReporter interface {
	FlowReport(report FlowReport)
}
