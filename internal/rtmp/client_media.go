package rtmp

import (
	"context"
	"errors"

	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// publisherSink 复用本地写入权的元数据接口，只适配协议包与关闭方法。
type publisherSink struct{ Publisher }

// WritePacket 补齐本地来源需要的消息流 ID 和块流 ID，保留服务器返回的时间戳。
func (s publisherSink) WritePacket(typ byte, stamp uint32, payload []byte) error {
	return s.Publisher.WritePacket(NewForwardedPacket(typ, payload, stamp))
}

// Close 直接注销本次代理持有的流，重试由代理管理层决定。
func (s publisherSink) Close() error {
	s.Stop(0)
	return nil
}

// PullTo 把远端流写入本地媒体源，让拉流代理复用现有发布入口。
func (p *Puller) PullTo(ctx context.Context, pub Publisher) error {
	return p.Run(ctx, publisherSink{pub})
}

// sourceReader 先送配置帧再读订阅队列，保证新播放器能解码缓存的关键帧。
type sourceReader struct {
	Source
	config []*Packet
	sub    Subscription
}

// ReadPacket 等待下一包或取消信号，区分源释放和订阅被踢掉。
func (s *sourceReader) ReadPacket(ctx context.Context) (uint8, uint32, []byte, error) {
	if len(s.config) > 0 {
		pkt := s.config[0]
		s.config = s.config[1:]
		return pkt.Type, pkt.Timestamp, pkt.PayloadBytes(), nil
	}
	select {
	case <-ctx.Done():
		return 0, 0, nil, context.Cause(ctx)
	case item, ok := <-s.sub.C():
		if !ok {
			err := s.sub.Err()
			if errors.Is(err, ring.ErrRingClosed) {
				err = errors.New("媒体源被释放")
			}
			return 0, 0, nil, err
		}
		pkt := item.Data
		return pkt.Type, pkt.Timestamp, pkt.PayloadBytes(), nil
	}
}

// PushFrom 订阅本地媒体源，建连或发送失败时也释放订阅。
func (p *Pusher) PushFrom(ctx context.Context, src Source) error {
	r := &sourceReader{Source: src, sub: src.Subscribe()}
	defer r.sub.Close()
	src.ConfigFrames(func(pkt *Packet) { r.config = append(r.config, pkt) })
	return p.Run(ctx, r)
}
