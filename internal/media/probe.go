package media

import (
	"context"
	"errors"
)

// ErrNoProber 表示这路流的来源不支持抓帧探测（没有实现 Prober）。
var ErrNoProber = errors.New("media: origin does not support probing")

// Player 是正在观看某路流的一个会话，字段对应官方 getMediaPlayerList 每一项里的连接信息。
type Player struct {
	// Sock 是会话的连接信息。
	Sock SockInfo
	// TypeID 是会话类型名（官方版是 C++ 类名），原样输出到 typeid 字段。
	TypeID string
}

// PlayerLister 是能列出观看者的来源。观看者分散在各协议的输出里，由输出层汇总后通过这个接口提供。
type PlayerLister interface{ Players() []Player }

// FrameInfo 是抓帧探测收到的一帧的摘要，字段对应官方 addProbe 响应里每一项。
type FrameInfo struct {
	Codec       CodecID
	DTS, PTS    int64
	RecvStamp   int64 // 从探测开始算起收到这一帧的毫秒数
	FrameSize   uint32
	Index       int
	KeyFrame    bool
	ConfigFrame bool
}

// Prober 是支持抓帧探测的来源：收集 ms 毫秒内流过的帧，到时间或 ctx 取消时返回。
type Prober interface {
	Probe(ctx context.Context, ms uint32) ([]FrameInfo, error)
}

// Players 返回当前观看者；来源没有汇总能力时返回空。
func (s *Source) Players() []Player {
	if o, ok := s.getOrigin().(PlayerLister); ok {
		return o.Players()
	}
	return nil
}

// Probe 对这路流做一次抓帧探测；来源不支持时返回 ErrNoProber。
func (s *Source) Probe(ctx context.Context, ms uint32) ([]FrameInfo, error) {
	o, ok := s.getOrigin().(Prober)
	if !ok {
		return nil, ErrNoProber
	}
	return o.Probe(ctx, ms)
}
