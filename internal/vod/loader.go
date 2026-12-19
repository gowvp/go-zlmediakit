package vod

import (
	"context"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
)

// maxTracks 与官方点播读取器的轨道上限一致。
const maxTracks = 16

// Protocol 默认不把点播再录制到 MP4，管理接口允许显式覆盖。
func Protocol(snap *config.Snapshot) media.ProtocolOption {
	o := media.NewProtocolOption(snap)
	o.EnableMP4 = false
	o.MaxTrack = maxTracks
	return o
}

// Loader 把播放生命周期绑定到服务进程，让请求返回后仍能继续播放。
func Loader(ctx context.Context, streams *rtmpmedia.Registry) func(Options) (uint64, error) {
	return func(o Options) (uint64, error) { return Load(ctx, streams, o) }
}
