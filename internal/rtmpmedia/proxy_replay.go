package rtmpmedia

import (
	"bytes"
	"slices"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// proxyReplay 只由当前拉流协程操作。重连时先收齐新输入的元数据和配置包，实际媒体到达后再交给原输出。
type proxyReplay struct {
	waiting      bool
	meta         any
	configs      []*rtmp.Packet
	last, offset uint32
}

// DetachProxy 直代理跟随上游退出，转换输出仍持有原来的播放环和发布权，只有重试结束才一起注销。
func (p *Publisher) DetachProxy(direct string) bool {
	s := p.stream
	if !p.replay.waiting && p.Source() == nil {
		return false
	}
	p.replay = proxyReplay{waiting: true, last: p.replay.last}
	if direct == media.SchemaRTMP {
		s.mu.Lock()
		s.flushCacheLocked()
		r := s.proxyRing
		s.proxyRing = nil
		s.reg.mu.Lock()
		if s.reg.sources[s.key] == s {
			delete(s.reg.sources, s.key)
		}
		s.registered = false
		s.reg.mu.Unlock()
		s.mu.Unlock()
		if r != nil {
			r.Close()
		}
		s.reg.svc.Media.Unregister(s.mediaSrc)
	}
	if direct == media.SchemaRTSP {
		s.closeRaw()
		for _, src := range s.sources() {
			if src.Schema() == direct {
				s.reg.svc.Media.Unregister(src)
			}
		}
	}
	return true
}

// WriteProxyPacket 同一输入的音视频共用时间偏移，保留两轨相对时间。配置包不作为重连成功的依据。
func (p *Publisher) WriteProxyPacket(pkt *rtmp.Packet) error {
	r := &p.replay
	if r.waiting {
		if pkt.IsConfigFrame() {
			// 每种类型只保留最后一包，最多两包，不让没有媒体的连接无限占用内存。
			r.configs = slices.DeleteFunc(r.configs, func(old *rtmp.Packet) bool { return old.Type == pkt.Type })
			r.configs = append(r.configs, pkt)
			return nil
		}
		if pkt.Type != rtmp.TypeVideo && pkt.Type != rtmp.TypeAudio {
			return nil
		}
		if err := p.resumeProxy(pkt.Timestamp); err != nil {
			return err
		}
	}
	if !pkt.IsConfigFrame() {
		pkt.Timestamp += r.offset
		if int32(pkt.Timestamp-r.last) > 0 {
			r.last = pkt.Timestamp
		}
	}
	return p.WritePacket(pkt)
}

// resumeProxy 首个媒体包衔接断开前的时间轴，编码变化时重新识别轨道，兼容时继续用原复用器。
func (p *Publisher) resumeProxy(first uint32) error {
	s, r := p.stream, &p.replay
	if !s.compatibleProxy(r) {
		if err := s.resetProxyTracks(); err != nil {
			return err
		}
	} else if s.outputs != nil && s.outputs.Sink().AllTrackReady() {
		s.outputReady.Store(true)
	}
	if r.meta != nil {
		if err := s.SetMetaData(r.meta); err != nil {
			return err
		}
	}
	for _, pkt := range r.configs {
		if err := s.WritePacket(pkt); err != nil {
			return err
		}
	}
	*r = proxyReplay{last: r.last, offset: r.last + 1 - first}
	return nil
}

// compatibleProxy 比较轨道种类、编码参数和最多两个配置包，忽略随网络波动的帧率与码率。
func (s *Stream) compatibleProxy(r *proxyReplay) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.configs) != len(r.configs) {
		return false
	}
	for _, pkt := range r.configs {
		if !slices.ContainsFunc(s.configs, func(old *rtmp.Packet) bool {
			return old.Type == pkt.Type && bytes.Equal(old.PayloadBytes(), pkt.PayloadBytes())
		}) {
			return false
		}
	}
	old, ok := loadMetaFromAMF(s.meta)
	next, ready := loadMetaFromAMF(r.meta)
	if ok != ready || videoCodecFromMeta(old["videocodecid"]) != videoCodecFromMeta(next["videocodecid"]) || audioCodecFromMeta(old["audiocodecid"]) != audioCodecFromMeta(next["audiocodecid"]) {
		return false
	}
	for _, key := range []string{"width", "height", "audiosamplerate", "audiosamplesize"} {
		if amfInt(old[key]) != amfInt(next[key]) {
			return false
		}
	}
	return amfBool(old["stereo"]) == amfBool(next["stereo"])
}

// resetProxyTracks 清空上一台摄像头留下的轨道、封包器和关键帧缓存，不关闭已有观众的订阅。
func (s *Stream) resetProxyTracks() error {
	s.trackMu.Lock()
	defer s.trackMu.Unlock()
	if s.outputs != nil {
		s.outputs.ResetTracks()
		if err := s.outputs.Sink().SetMaxTrackCount(int(s.option.MaxTrack)); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pktCache.clear()
	if s.proxyRing != nil {
		s.proxyRing.ClearCache()
	}
	s.tracks, s.configs, s.stampOrder = nil, nil, nil
	s.mute, s.startup, s.probe, s.startupErr = nil, nil, nil, nil
	s.held, s.heldErr = heldFrames{}, nil
	s.meta, s.hasMeta, s.haveVideo = nil, false, false
	s.recreateMeta, s.pendingMetaRing, s.allReady = false, false, false
	clear(s.stamps)
	s.mux = NewMuxer(s.cfg, s.onMuxPacket)
	s.demux = NewDemuxer(s.cfg, s, nil)
	return nil
}
