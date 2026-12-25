package rtmpmedia

import (
	"log/slog"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// rtcOutput 将推流复用器已整理好的帧送入 RTMP 包环，鉴权和会话所有权留在原推流端。
type rtcOutput struct {
	stream *Stream
	parent *media.Muxer
}

// RTCOutput 接入进程的媒体源表，未提供全局登记服务时不创建对外输出。
func (r *Registry) RTCOutput(tuple media.MediaTuple, opt media.ProtocolOption) media.Output {
	if r.svc.Media == nil {
		return nil
	}
	return &rtcOutput{stream: r.newRTCStream(tuple, opt)}
}

// newRTCStream 复用上游整理好的轨道和时间戳，封装后的包直接给播放器，
// 避免再次解包或把 Opus 元数据改成静音 AAC。
func (r *Registry) newRTCStream(tuple media.MediaTuple, opt media.ProtocolOption) *Stream {
	cfg := r.cfg()
	cfg.DirectProxy = true
	src := media.NewSource(media.SchemaRTMP, tuple, cfg.EnableVhost, nil)
	s := &Stream{
		reg: r, key: tuple.ShortURL(), cfg: cfg, tuple: tuple, option: opt, owned: true,
		mediaSrc: src, counter: src, demand: media.NewDemand(opt.RTMPDemand),
	}
	s.mux = NewMuxer(cfg, s.writeMuxPacket)
	src.SetAttachment(s)
	return s
}

// AttachMuxer 保留推流端的复用器，等待轨道就绪后再取已设置的来源。
func (o *rtcOutput) AttachMuxer(m *media.Muxer) { o.parent = m }

// AddTrack 复用已经就绪的轨道生成序列头，避免重新猜测编码参数。
func (o *rtcOutput) AddTrack(t media.Track) bool {
	o.stream.mux.OnTrack(t)
	return true
}

// AddTrackCompleted 在第一帧入环前准备配置和元数据，让新订阅者可以直接解码。
func (o *rtcOutput) AddTrackCompleted() {
	s := o.stream
	origin := o.parent.Origin()
	s.mediaSrc.SetOrigin(origin)
	// RTSP与PS-RTP直播派生H264/H265输出借用已转移的原编码帧，不改变其他封装器的包体。
	if origin != nil && (origin.Type() == media.OriginRTSPPush || origin.Type() == media.OriginRTPPush) && s.mux.supportsColdReplay() {
		switch e := s.mux.vEnc.(type) {
		case *h264Encoder:
			e.segmented = true
		case *h265Encoder:
			e.segmented = true
		}
	}
	o.attachColdReplay(origin)
	s.mux.OnTracksDone()
	s.mu.Lock()
	s.setMetaLocked(s.mux.Metadata())
	s.mu.Unlock()
}

// attachColdReplay 仅对已支持的直播轨道启用父 GOP 按需回放，PS 还需来源完整性检查。
func (o *rtcOutput) attachColdReplay(origin media.Origin) {
	s := o.stream
	if !s.option.RTMPDemand || origin == nil || !s.mux.supportsColdReplay() {
		return
	}
	switch origin.Type() {
	case media.OriginRTSPPush:
		s.bridgeParent = o.parent
	case media.OriginRTPPush:
		ps, ok := origin.(interface {
			SupportsPSColdReplay() bool
			CanReplayPSHistory() bool
			EnablePSColdHistory()
		})
		if !ok || !ps.SupportsPSColdReplay() {
			return
		}
		s.bridgeParent = o.parent
		s.bridgeAllowed = ps.CanReplayPSHistory
		ps.EnablePSColdHistory()
	}
}

// InputFrame 在首个媒体包入环后登记并唤醒等流连接，同名争用失败时结束本次推流。
func (o *rtcOutput) InputFrame(f media.Frame) bool {
	s := o.stream
	if s.bridgeParent == nil && !s.demand.Admit(o.clearCache) {
		return false
	}
	s.trackMu.Lock()
	if s.bridgeParent != nil && !s.bridgeAdmitLocked() {
		s.trackMu.Unlock()
		return false
	}
	err := s.mux.OnFrame(f)
	s.trackMu.Unlock()
	if err != nil || s.lost.Load() {
		slog.Warn("WebRTC 转 RTMP 失败", "stream", s.tuple.Stream, "err", err, "conflict", s.lost.Load())
		s.mediaSrc.Close(true)
		return false
	}
	s.reg.announce(s)
	return true
}

// clearCache 在最后一名观众离开后清掉旧帧，让按需播放从新的关键帧开始。
func (o *rtcOutput) clearCache() {
	o.stream.clearCache()
}

// ReaderCount 提供当前包环的读者数，让复用器可以合计各协议观众。
func (o *rtcOutput) ReaderCount() int { return o.stream.mediaSrc.ReaderCount() }

// IsEnabled 连同待清理的缓存一起判断，确保无人观看时还能触发最后一次清理。
func (o *rtcOutput) IsEnabled() bool {
	s := o.stream
	if s.bridgeParent != nil {
		return !s.bridgeCold.Load() || s.mediaSrc.ReaderCount() > 0
	}
	return s.demand.Enabled()
}

// ResetTracks 结束旧轨道的订阅，避免新轨道复用上次推流的配置和缓存。
func (o *rtcOutput) ResetTracks() {
	s := o.stream
	o.Close()
	o.stream = s.reg.newRTCStream(s.tuple, s.option)
}

// Close 刷出末帧并立即注销，WebRTC 推流结束后不进入 RTMP 续推等待。
func (o *rtcOutput) Close() {
	s := o.stream
	s.trackMu.Lock()
	s.bridgeStopped.Store(true)
	s.mux.Flush()
	s.trackMu.Unlock()
	s.Stop(0)
}
