package rtmpmedia

import (
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// RTMP_GOP_SIZE 是 GOP 环形缓存的默认组数，与官方 RTMP_GOP_SIZE 一致。
const RTMP_GOP_SIZE = 512

const (
	// defaultContinuePushMS 是 protocol.continue_push_ms 的默认值：推流异常断开后保留流 15 秒。
	defaultContinuePushMS = 15000

	// defaultMaxStreamWait 是 general.maxStreamWaitMS 的默认值：播放时流还没出现，最多等 15 秒。
	defaultMaxStreamWait = 15 * time.Second
)

// Config 控制 RTMP 媒体源桥接行为，对应 config.ini 的 rtmp.* 与 general.maxStreamWaitMS 等项。
type Config struct {
	// DirectProxy 对应 rtmp.directProxy：为真时播放端收到推流端的原始 RTMP 包。
	DirectProxy bool
	// Enhanced 对应 rtmp.enhanced：为真时重新封装走 Enhanced RTMP（hvc1、Opus FourCC 等）。
	Enhanced bool
	// ContinuePushMS 对应 protocol.continue_push_ms，推流异常断开后的保留时长。
	ContinuePushMS int
	// MaxStreamWait 对应 general.maxStreamWaitMS，播放等待流出现的超时。
	MaxStreamWait time.Duration
	// EnableVhost 对应 general.enableVhost，决定登记到全局媒体源表时是否保留推流地址里的虚拟主机。
	EnableVhost bool
	// RingSize 是 GOP 缓存组数，0 表示用 RTMP_GOP_SIZE。
	RingSize int
	// ProtocolDemux 为真时即便 directProxy 也会在 allTrackReady 之后继续解复用，
	// 与官方在 MultiMediaSourceMuxer 仍启用时的行为一致（用于校验非法 Enhanced 包等）。
	ProtocolDemux bool
	// Muxer 保存本次推流使用的多协议输出配置。
	Muxer media.MuxerConfig
	// Sink 是首帧识别和转协议共用的轨道等待和缓存设置。
	Sink media.SinkConfig
	// MergeWriteMS 对应 general.mergeWriteMS：为正时播放端按这个时间窗成批收到数据，0 或负数表示逐包发出。
	// 每个包到来时都重新取一次配置，所以热加载后立即对已在推的流生效。
	MergeWriteMS int
}

// ConfigFrom 从配置快照读出 RTMP 媒体源用到的各项：rtmp.directProxy、rtmp.enhanced、
// protocol.continue_push_ms、general.maxStreamWaitMS、general.enableVhost。
// 每次要新建一路流时重新读，这样配置热加载之后新推的流立刻按新值工作。
func ConfigFrom(snap *config.Snapshot) Config {
	return Config{
		DirectProxy:    snap.Bool("rtmp.directProxy"),
		Enhanced:       snap.Bool("rtmp.enhanced"),
		ContinuePushMS: snap.Int("protocol.continue_push_ms"),
		MaxStreamWait:  snap.Duration("general.maxStreamWaitMS", time.Millisecond),
		EnableVhost:    snap.Bool("general.enableVhost"),
		MergeWriteMS:   snap.Int("general.mergeWriteMS"),
		Muxer: media.MuxerConfig{
			NoneReaderDelay: snap.Duration("general.streamNoneReaderDelayMS", time.Millisecond),
			GopCache:        snap.Int("rtp_proxy.gop_cache"),
			RecordApp:       snap.Get("record.appName"),
			PortRange:       snap.Get("rtp_proxy.port_range"),
		},
		Sink: media.SinkConfig{
			WaitTrackReady:    snap.Duration("general.wait_track_ready_ms", time.Millisecond),
			WaitAddTrack:      snap.Duration("general.wait_add_track_ms", time.Millisecond),
			WaitAudioData:     snap.Duration("general.wait_audio_track_data_ms", time.Millisecond),
			UnreadyFrameCache: snap.Int("general.unready_frame_cache"),
		},
	}
}

// ringCap 返回实际使用的环大小，至少为 1。
func (c Config) ringCap() int {
	if c.RingSize < 1 {
		return RTMP_GOP_SIZE
	}
	return c.RingSize
}
