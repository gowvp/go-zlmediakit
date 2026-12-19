package hls

import (
	"context"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// Service 是 HTTP 文件服务访问 hls 流的入口：按地址找到 hls 流，为每个 Cookie 会话创建统计对象。
type Service struct{ env *Env }

// NewService 创建服务，env 和 HLS 输出共用。
func NewService(env *Env) *Service { return &Service{env: env} }

// OutputFactory 返回 HLS 录制输出的工厂，供 RTMP 推流侧的 Muxer 挂接。
func (s *Service) OutputFactory() media.OutputFactory { return s.env.Factory() }

// Find 按流标识找 hls 流；流还没注册时会触发 on_stream_not_found，并最多等 general.maxStreamWaitMS，
// 好让按需拉流有机会把流推起来。流不在线、等待超时或 ctx 取消时返回 nil。
func (s *Service) Find(ctx context.Context, info media.MediaInfo, sock media.SockInfo) *Media {
	if info.Schema != media.SchemaHLSFMP4 {
		info.Schema = schemaHLS
	}
	src := s.env.Registry.FindWait(ctx, info, &sock)
	if src == nil {
		return nil
	}
	m, _ := src.Attachment().(*Media)
	return m
}

// NewPlayer 为一个播放会话创建统计对象，会话的生命周期跟着它的 Cookie。
func (s *Service) NewPlayer(info media.MediaInfo, sock media.SockInfo) *Player {
	return NewPlayer(s.env, info, sock)
}
