// Package rtpserver 实现 GB28181 等 RTP 收流：UDP、TCP 被动、TCP 主动三种接入方式，
// TCP 的 2 字节长度分帧（含 ehome、RTSP 交织格式和丢包后的上下文恢复）、SSRC 过滤、超时检测，
// 以及 openRtpServer 等接口背后的服务表和端口分配。
//
// 对外效果和官方版一致：同一个 stream_id 只能开一个服务；收到第一个 RTP 包时走 on_publish 鉴权，
// 鉴权期间最多缓存 10 秒的帧；超过 rtp_proxy.timeoutSec 没有数据，服务被移除并发出 on_rtp_server_timeout。
// 负载只接 PS 和 TS（GB28181 的实际用法）。
package rtpserver

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// 本包用到的固定参数。
const (
	// rtpSchema 是收流处理对象在 Hook 请求里用的协议名。
	rtpSchema = "rtp"

	// defaultApp 是 openRtpServer 等接口不传 app 时用的应用名，对应官方的 kRtpAppName。
	defaultApp = "rtp"

	// maxCachedFrame 是首包鉴权完成之前最多缓存多久的帧，足够等 on_publish 的响应。
	maxCachedFrame = 10 * time.Second

	// checkInterval 是超时检查的间隔。
	checkInterval = 3 * time.Second

	// defaultPauseSeconds 是 pauseRtpCheck 不带秒数时暂停超时检查的时长（NAT 映射有效期一般不长）。
	defaultPauseSeconds = 300

	// rtcpInterval 是向发送端回 RTCP RR 的最短间隔。
	rtcpInterval = 5 * time.Second

	// maxPS 是 PS、TS 负载合帧的单帧缓存上限，超过后强制输出一帧。
	maxPS = 32 * 1024

	// tcpAcceptBacklog 是 TCP 被动监听的积压队列长度（官方是 1024）。
	tcpAcceptBacklog = 1024

	// illegalConnTimeout 是 TCP 连接建立后一直没有收到合法 RTP 包就断开的时间。
	illegalConnTimeout = 10 * time.Second
)

// OnlyTrack 是只接收哪类轨道：0 全部，1 只音频，2 只视频（openRtpServer 的 only_track 参数）。
type OnlyTrack int

// only_track 的取值，和官方 RtpProcess::OnlyTrack 一致。
const (
	TrackAll OnlyTrack = iota
	TrackOnlyAudio
	TrackOnlyVideo
)

// Hooks 是收流用到的回调：推流鉴权、无人观看、流量统计、收流超时。由 hook.Client 实现；测试里换成假的。
type Hooks interface {
	Publish(ctx context.Context, info media.MediaInfo, origin media.OriginType, s hook.Session) (media.ProtocolOption, error)
	StreamNoneReader(ctx context.Context, src *media.Source, autoClose bool) bool
	FlowThresholdReached(totalBytes uint64) bool
	FlowReport(ctx context.Context, info media.MediaInfo, s hook.Session, totalBytes, duration uint64, isPlayer bool)
	RtpServerTimeout(ctx context.Context, localPort uint16, t media.MediaTuple, tcpMode int, reusePort bool, ssrc uint32)
	SendRtpStopped(ctx context.Context, t media.MediaTuple, ssrc string, origin media.OriginType, originURL, msg string, errCode int)
}

// Env 是收流服务用到的外部对象，由 main（或测试）创建后传入。
type Env struct {
	// Config 是配置中心，必填。
	Config *config.Config
	// Registry 是流注册表，必填：收流成功后流按已开启的转协议类型登记在里面。
	Registry *media.Registry
	// Hooks 为空时全部按「放行、不回调」处理。
	Hooks Hooks
	// Factory 为空时用默认的轨道注册表。
	Factory *media.Factory
	// Outputs 是各协议输出的工厂，为空表示还没有可用的输出。
	Outputs map[media.OutputKind]media.OutputFactory
	// RTC 表示本进程已开启 WebRTC 播放监听。
	RTC bool
	// CheckInterval 是超时检查的间隔，为 0 时用 3 秒；测试里缩短它。
	CheckInterval time.Duration
	// Sessions 是会话登记表，RTP 连接登记在里面（getAllSession 能看到）；为空时创建一张私有的。
	Sessions *netx.Registry
	// Clock 为空时用系统时钟；测试传入假时钟。
	Clock func() time.Time

	// factoryOnce 保护各路首包共用的轨道工厂，单条流的锁只能保护自己的解码器。
	factoryOnce sync.Once
}

// now 返回当前时间。
func (e *Env) now() time.Time {
	if e.Clock != nil {
		return e.Clock()
	}
	return time.Now()
}

// factory 让同时到达的首包共用同一份注册表。调用方没有提供时，只初始化一次默认工厂。
func (e *Env) factory() *media.Factory {
	e.factoryOnce.Do(func() {
		if e.Factory == nil {
			e.Factory = media.NewFactory()
		}
	})
	return e.Factory
}

// muxerConfig 按配置快照生成 Muxer 的配置，键名和官方 config.ini 一致。
func (e *Env) muxerConfig() media.MuxerConfig {
	snap := e.Config.Snapshot()
	return media.MuxerConfig{
		Sink: media.SinkConfig{
			WaitTrackReady:    snap.Duration("general.wait_track_ready_ms", time.Millisecond),
			WaitAddTrack:      snap.Duration("general.wait_add_track_ms", time.Millisecond),
			WaitAudioData:     snap.Duration("general.wait_audio_track_data_ms", time.Millisecond),
			UnreadyFrameCache: snap.Int("general.unready_frame_cache"),
		},
		NoneReaderDelay:      snap.Duration("general.streamNoneReaderDelayMS", time.Millisecond),
		GopCache:             snap.Int("rtp_proxy.gop_cache"),
		RTCAudio:             e.RTC,
		RecordApp:            snap.Get("record.appName"),
		BroadcastPlayerCount: snap.Bool("general.broadcast_player_count_changed"),
		PortRange:            snap.Get("rtp_proxy.port_range"),
		Clock:                e.Clock,
	}
}

// outputSchemas 返回转协议选项开启的输出各自登记的协议名，顺序和官方一致。MP4 录制不登记流。
func outputSchemas(o media.ProtocolOption) []string {
	var out []string
	for _, p := range []struct {
		on     bool
		schema string
	}{
		{o.EnableRTMP, media.SchemaRTMP},
		{o.EnableRTSP, "rtsp"},
		{o.EnableHLS, media.SchemaHLS},
		{o.EnableHLSFMP4, media.SchemaHLSFMP4},
		{o.EnableTS, "ts"},
		{o.EnableFMP4, "fmp4"},
	} {
		if p.on {
			out = append(out, p.schema)
		}
	}
	return out
}

// checkInterval 返回超时检查间隔。
func (e *Env) checkInterval() time.Duration {
	if e.CheckInterval > 0 {
		return e.CheckInterval
	}
	return checkInterval
}

// logClose 记录关闭连接时的错误。
func logClose(err error) { slog.Debug("关闭连接失败", "err", err) }
