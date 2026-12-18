package rtmpmedia

import "time"

// RTMP_GOP_SIZE 是 GOP 环形缓存的默认组数，与官方 RTMP_GOP_SIZE 一致。
const RTMP_GOP_SIZE = 512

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
	// RingSize 是 GOP 缓存组数，0 表示用 RTMP_GOP_SIZE。
	RingSize int
	// ProtocolDemux 为真时即便 directProxy 也会在 allTrackReady 之后继续解复用，
	// 与官方在 MultiMediaSourceMuxer 仍启用时的行为一致（用于校验非法 Enhanced 包等）。
	ProtocolDemux bool
}

// ringCap 返回实际使用的环大小，至少为 1。
func (c Config) ringCap() int {
	if c.RingSize < 1 {
		return RTMP_GOP_SIZE
	}
	return c.RingSize
}
