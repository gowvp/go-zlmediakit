package rtspserver

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// sharedBridge 让同一实时 RTMP 源的单播 RTSP 观众共享编码和 GOP 环。
// srv.bridgeMu 保护 refs；mu 只保护所属源的生产者和真实读者，不阻塞其他源。
type sharedBridge struct {
	mu           sync.Mutex
	out          *live
	mux          *media.Muxer
	refs, active int
	replayGOPs   int
	sub          *ring.Subscriber[media.FrameRef]
	cancel       context.CancelFunc
	done         chan struct{}
	ended        atomic.Bool
}

// acquireBridge 在 DESCRIBE 阶段先分配共享 SSRC，SETUP 和 PLAY 才能宣告同一同步源。
// 来源更新 SDP 时新会话延用独占路径，避免新旧轨道错误共用。
func (s *session) acquireBridge(mux *media.Muxer, out *live) *live {
	srv := s.srv
	srv.bridgeMu.Lock()
	defer srv.bridgeMu.Unlock()
	if srv.bridges == nil {
		srv.bridges = make(map[*media.Source]*sharedBridge)
	}
	b := srv.bridges[s.source]
	if b != nil && (b.out.SDP() != out.SDP() || b.ended.Load()) {
		return out
	}
	if b == nil {
		replay := mux.RTSPReplayGOPs()
		out.packets = ring.New[*rtp.Packet](ring.DefaultMaxSize, replay, nil)
		b = &sharedBridge{out: out, mux: mux, replayGOPs: replay}
		srv.bridges[s.source] = b
	}
	b.refs++
	s.bridge = b
	return b.out
}

// privateBridgeForMulticast 组播的原有发送端已经一次编码供所有组成员用，不额外共享或改变其读者语义。
func (s *session) privateBridgeForMulticast() error {
	if s.bridge == nil {
		return nil
	}
	out := &live{tracks: s.stream.tracks, sdp: s.stream.SDP()}
	for _, desc := range out.tracks {
		if err := s.srv.packetizer(out, desc); err != nil {
			return err
		}
	}
	s.releaseBridge()
	s.stream = out
	return nil
}

// activateBridge 首位 PLAY 才订阅源级帧环，后续观众增加同一个物理订阅代表的人数。
// 所有观众仍拥有各自网络队列、RTCP 报告和传输控制。
func (s *session) activateBridge() {
	b := s.bridge
	if b == nil || s.bridgeActive {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ended.Load() {
		return
	}
	b.active++
	s.bridgeActive = true
	if b.active > 1 {
		b.sub.SetReaderCount(b.active)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	b.done = make(chan struct{})
	b.sub = b.mux.SubscribeLive(media.SchemaRTSP)
	go b.run(ctx, s.srv, b.sub, b.done)
}

// releaseBridge 会话工作协程退出后释放共享读者。最后一个活跃观众离开停止生产并清缓存，
// 原有仅 DESCRIBE/SETUP 会话仍保持同一 SSRC；最后一个会话退出释放整个共享环。
// 允许超长：读者层级关闭、生产端停止及缓存释放需要在同一锁内串行。
func (s *session) releaseBridge() {
	b := s.bridge
	if b == nil {
		return
	}
	srv := s.srv
	b.mu.Lock()
	if s.bridgeActive {
		b.active--
		s.bridgeActive = false
		if b.active > 0 {
			b.sub.SetReaderCount(b.active)
		} else {
			b.cancel()
			<-b.done
			b.sub = nil
			// 所有生产者均已结束；清理上次待发批次和 GOP，不在无人观看期间持续编码。
			b.out.cache.mu.Lock()
			b.out.cache.cache = nil
			b.out.cache.last = [2]uint64{}
			b.out.cache.mu.Unlock()
			b.out.packets.ClearCache()
			for _, flush := range b.out.encodeFlush {
				if flush != nil {
					_ = flush() // 尽力清理：丢弃上一周期尾帧
				} // 丢弃上一观看周期未发出的尾帧
			}
			for i := range b.out.latest {
				b.out.latest[i].Store(nil)
			}
		}
	}
	b.mu.Unlock()
	srv.bridgeMu.Lock()
	defer srv.bridgeMu.Unlock()
	b.refs--
	if b.refs == 0 {
		b.out.packets.Close()
		if srv.bridges[s.source] == b {
			delete(srv.bridges, s.source)
		}
	}
	s.bridge = nil
}

// run 是一路源唯一的实时 RTP 打包生产者，不接触任何会话的网络或报告上下文。
func (b *sharedBridge) run(ctx context.Context, srv *Server, sub *ring.Subscriber[media.FrameRef], done chan struct{}) {
	defer close(done)
	defer sub.Close()
	defer func() {
		if ctx.Err() == nil {
			// 正常停推时源已不再产帧，先送出编码器暂存的最后一个 NAL，再关闭播放环。
			if flush := b.out.encodeFlush[media.TrackVideo]; flush != nil {
				for _, p := range flush() {
					b.emit(srv, p, p.KeyStart)
				}
			}
			b.ended.Store(true)
			b.out.cache.flushTo(b.out.packets)
			b.out.packets.Close()
		}
	}()
	videoSent := sub.ReplayLen() == 0 || b.out.encode[media.TrackVideo] == nil
	for {
		select {
		case <-ctx.Done():
			return
		case item, ok := <-sub.C():
			if !ok {
				return
			}
			f := item.Data.Value()
			if !videoSent && f.Codec.TrackType() == media.TrackAudio {
				videoSent = true
				if flush := b.out.encodeFlush[media.TrackVideo]; flush != nil {
					for _, p := range flush() {
						b.emit(srv, p, p.KeyStart)
					}
				}
			}
			for i, p := range b.out.encodeFrame(f) {
				b.emit(srv, p, packetKey(f, i, p))
			}
		}
	}
}

// emit 将共享打包完成的RTP包写入播放环并保留GOP标记。
func (b *sharedBridge) emit(srv *Server, p *rtp.Packet, key bool) {
	b.out.latest[p.Type].Store(p)
	b.out.cache.writeToGroup(b.out.packets, p, key, srv.merge(), b.out.encode[media.TrackVideo] == nil)
}
