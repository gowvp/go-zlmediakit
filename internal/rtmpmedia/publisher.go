package rtmpmedia

import (
	"github.com/gowvp/go-zlmediakit/internal/media"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// Publisher 是推流端写入权，包装 Stream 并实现 rtmp.Publisher。
type Publisher struct {
	stream *Stream
	replay proxyReplay
	// continuePush 是这一次推流连接异常断开后保留流的时长：取自这次连接鉴权时拿到的选项（protocol.continue_push_ms
	// 被 on_publish 应答覆盖后的值），所以接管同一路流的新连接按它自己的选项算，和官方版一致。
	continuePush time.Duration
}

// ContinuePush 返回异常断开后的保留时长。
func (p *Publisher) ContinuePush() time.Duration { return p.continuePush }

// Stop 结束推流。
func (p *Publisher) Stop(hold time.Duration) { p.stream.Stop(hold) }

// SetMetaData 断线恢复时暂存声明，避免只握手未出帧的连接污染原有输出。
func (p *Publisher) SetMetaData(meta any) error {
	if p.replay.waiting {
		p.replay.meta = meta
		return nil
	}
	return p.stream.SetMetaData(meta)
}

// WritePacket 写入音视频包。
func (p *Publisher) WritePacket(pkt *rtmp.Packet) error { return p.stream.WritePacket(pkt) }

// Source 在首个媒体批次登记后才公开来源，配置帧不能单独触发代理添加成功。
func (p *Publisher) Source() *media.Source {
	s := p.stream
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	if !s.registered || p.replay.waiting {
		return nil
	}
	return s.mediaSrc
}

// Playback 由点播文件提供，转协议后的媒体源也通过同一个控制器操作播放时钟。
type Playback interface {
	media.Seeker
	media.Pauser
	media.SpeedSetter
}

// SetPlayback 在写入首包、对外登记之前绑定点播控制器，直播源默认不支持跳转和倍速。
func (p *Publisher) SetPlayback(control Playback, durationSec float64) {
	p.stream.playback = control
	if m := p.stream.outputs; m != nil {
		m.SetDurationSec(durationSec)
	}
}

// SetRawRTSP 在 rtsp.directProxy 直通时用上游原始 RTP 的 rtsp 源替换转封装生成的 rtsp 输出。
// 每次连上上游、拿到 SDP 后调用；closeRaw 在断线、代理删除时关闭这个源的包环。
func (p *Publisher) SetRawRTSP(src *media.Source, closeRaw func()) {
	p.stream.setRawRTSP(src, closeRaw)
}
