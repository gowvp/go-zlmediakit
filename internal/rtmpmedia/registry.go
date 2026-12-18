package rtmpmedia

import (
	"context"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// Registry 实现 rtmp.Handler：登记流、续推与播放等待，供 MediaServer RTMP 服务接入。
type Registry struct {
	mu      sync.Mutex
	sources map[string]*Stream
	changed chan struct{}
	cfg     Config
}

// NewRegistry 用配置创建登记表。
func NewRegistry(cfg Config) *Registry {
	if cfg.ContinuePushMS == 0 {
		cfg.ContinuePushMS = 15000
	}
	if cfg.MaxStreamWait == 0 {
		cfg.MaxStreamWait = 15 * time.Second
	}
	return &Registry{
		sources: map[string]*Stream{},
		changed: make(chan struct{}),
		cfg:     cfg,
	}
}

// streamKey 是流在表里的键。
func streamKey(info rtmp.MediaInfo) string {
	return info.Vhost + "/" + info.App + "/" + info.Stream
}

// Publish 实现 rtmp.Handler。
func (r *Registry) Publish(ctx context.Context, info rtmp.MediaInfo, _ rtmp.Peer) (rtmp.Publisher, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := streamKey(info)
	s := r.sources[key]
	if s == nil {
		s = newStream(r, key, r.cfg)
		r.sources[key] = s
	}
	if s.owned {
		return nil, rtmp.ErrAlreadyPublishing
	}
	if s.release != nil {
		s.release.Stop()
		s.release = nil
	}
	s.owned = true
	return &Publisher{stream: s}, nil
}

// AuthPlay 播放鉴权（默认放行）。
func (r *Registry) AuthPlay(context.Context, rtmp.MediaInfo, rtmp.Peer) error { return nil }

// FindSource 实现 rtmp.Handler。
func (r *Registry) FindSource(ctx context.Context, info rtmp.MediaInfo, _ rtmp.Peer) (rtmp.Source, error) {
	timer := time.NewTimer(r.cfg.MaxStreamWait)
	defer timer.Stop()
	key := streamKey(info)
	for {
		r.mu.Lock()
		s, changed := r.sources[key], r.changed
		r.mu.Unlock()
		if s != nil && s.registered {
			return s, nil
		}
		select {
		case <-changed:
		case <-timer.C:
			return nil, rtmp.ErrStreamNotFound
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// register 让一路流对播放端可见并唤醒等待中的播放连接。
func (r *Registry) register(s *Stream) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.registerLocked(s)
}

// registerLocked 让一路流对播放端可见并唤醒等待中的播放连接；调用方须持有 r.mu。
func (r *Registry) registerLocked(s *Stream) {
	if s.registered {
		return
	}
	s.registered = true
	close(r.changed)
	r.changed = make(chan struct{})
}

// dropLocked 注销一路流并关闭 GOP 环；调用方须持有 r.mu。
func (r *Registry) dropLocked(s *Stream) {
	if r.sources[s.key] == s {
		delete(r.sources, s.key)
	}
	s.registered = false
	if s.proxyRing != nil {
		s.proxyRing.Close()
	}
}
