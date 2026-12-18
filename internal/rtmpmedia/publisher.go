package rtmpmedia

import (
	"time"

	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// Publisher 是推流端写入权，包装 Stream 并实现 rtmp.Publisher。
type Publisher struct {
	stream *Stream
}

// ContinuePush 返回异常断开后的保留时长。
func (p *Publisher) ContinuePush() time.Duration { return p.stream.ContinuePush() }

// Stop 结束推流。
func (p *Publisher) Stop(hold time.Duration) { p.stream.Stop(hold) }

// SetMetaData 设置元数据。
func (p *Publisher) SetMetaData(meta any) error { return p.stream.SetMetaData(meta) }

// WritePacket 写入音视频包。
func (p *Publisher) WritePacket(pkt *rtmp.Packet) error { return p.stream.WritePacket(pkt) }
