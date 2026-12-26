package rtmpmedia

import (
	"context"
	"log/slog"
	"slices"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// initOutputs 把推流器接到统一帧环上，RTMP 直通仍用原来的包环，避免重复封装。
func (s *Stream) initOutputs() {
	svc := s.reg.svc
	if svc.Hooks == nil && svc.HLS == nil && svc.HLSFMP4 == nil && svc.MP4 == nil && !s.option.EnableRTSP && !s.option.EnableTS && !s.option.EnableFMP4 {
		return
	}
	cfg := s.cfg.Muxer
	cfg.Sink = s.cfg.Sink
	cfg.DirectReaders = s.directReaders
	factories := map[media.OutputKind]media.OutputFactory{media.OutputHLS: svc.HLS, media.OutputHLSFMP4: svc.HLSFMP4, media.OutputMP4: svc.MP4}
	events := media.MuxerEvents{
		AllTrackReady: func([]media.Track) { s.outputReady.Store(true) },
		NoneReader:    s.onNoneReader,
		CloseSource:   func() bool { return s.mediaSrc.Close(false) },
	}
	s.outputs = svc.Media.NewMuxer(s.tuple, s.option, factories, cfg, events)
	s.outputs.SetOrigin(s)
	for _, output := range []struct {
		enabled bool
		schema  string
	}{
		{s.option.EnableRTSP, media.SchemaRTSP},
		{s.option.EnableTS, media.SchemaTS},
		{s.option.EnableFMP4, media.SchemaFMP4},
	} {
		if !output.enabled {
			continue
		}
		src := media.NewSource(output.schema, s.outputs.Tuple(), s.cfg.EnableVhost, nil)
		src.SetOrigin(s)
		src.SetAttachment(s.outputs)
		s.outMu.Lock()
		s.outputSources = append(s.outputSources, src)
		s.outMu.Unlock()
	}
}

// sources 返回转协议输出源的快照，登记和注销都在锁外操作，避免回调里再查询时死锁。
func (s *Stream) sources() []*media.Source {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	return slices.Clone(s.outputSources)
}

// directReaders 合计不经过转封装器的直通读者：RTMP 播放连接，以及直通的原始 RTSP 输出上的播放连接。
func (s *Stream) directReaders() int {
	n := s.mediaSrc.ReaderCount()
	s.outMu.Lock()
	raw := s.rawRTSP
	s.outMu.Unlock()
	if raw != nil {
		n += raw.ReaderCount()
	}
	return n
}

// setRawRTSP 用拉流代理直通的原始 rtsp 源替换转封装生成的 rtsp 输出，登记、注销和读者计数沿用同一套流程。
// 重连时再次调用会换成新的源，旧源由断线处理关闭和注销。
func (s *Stream) setRawRTSP(src *media.Source, closeRaw func()) {
	src.SetOrigin(s)
	s.outMu.Lock()
	defer s.outMu.Unlock()
	s.rawRTSP, s.rawClose = src, closeRaw
	if i := slices.IndexFunc(s.outputSources, func(o *media.Source) bool { return o.Schema() == media.SchemaRTSP }); i >= 0 {
		s.outputSources[i] = src
		return
	}
	s.outputSources = append(s.outputSources, src)
}

// closeRaw 关闭直通源的包环，上游断开或代理删除后播放连接不能继续等待不会再来的包。
func (s *Stream) closeRaw() {
	s.outMu.Lock()
	closeRaw := s.rawClose
	s.outMu.Unlock()
	if closeRaw != nil {
		closeRaw()
	}
}

// Muxer 让 RTP 外发和协议消费者从同一路媒体源取得可订阅的帧环。
func (s *Stream) Muxer() *media.Muxer { return s.outputs }

// TotalReaders 合计 RTMP 直通和转协议读者，未接入帧环时只统计原始流。
func (s *Stream) TotalReaders() int {
	if s.outputs != nil {
		return s.outputs.TotalReaders()
	}
	if s.mediaSrc == nil {
		return 0
	}
	return s.mediaSrc.ReaderCount()
}

// OnReaderChanged 在直通订阅变化后重算无人观看定时器，让转协议和原始流共用一个关流策略。
func (s *Stream) OnReaderChanged(src *media.Source, size int) {
	if s.outputs != nil {
		s.outputs.OnReaderChanged(src, size)
	}
}

// announceOutputs 等 RTMP 名称争用结束且轨道全部就绪后再登记，回调中允许查询和关闭这路流。
func (s *Stream) announceOutputs() {
	r := s.reg
	r.mu.Lock()
	ready := s.registered && s.outputReady.Swap(false)
	r.mu.Unlock()
	if !ready {
		return
	}
	s.outputs.OnReaderChanged(nil, s.TotalReaders())
	for _, src := range s.sources() {
		if err := r.svc.Media.Register(src); err != nil {
			if s.rejectPublishConflict(err) {
				return
			}
			slog.Warn("登记转协议流失败", "url", src.URL(), "err", err)
			continue
		}
		r.mu.Lock()
		dead := s.dead
		r.mu.Unlock()
		if dead {
			r.svc.Media.Unregister(src)
		}
	}
}

// onNoneReader 用实际登记的输出通知 Hook，回复期间新增读者时继续保留推流。
func (s *Stream) onNoneReader() {
	svc := s.reg.svc
	if svc.Hooks == nil {
		return
	}
	src := s.mediaSrc
	t := s.outputs.Tuple()
	if s.option.EnableHLS {
		if h := svc.Media.Find(media.SchemaHLS, t.Vhost, t.App, t.Stream); h != nil {
			src = h
		}
	}
	if svc.Hooks.StreamNoneReader(context.Background(), src, s.option.AutoClose) {
		s.mediaSrc.Close(false)
	}
}

// closeOutputs 在最后一次解包结束后关闭帧环，避免尚未就绪的流在退出后又创建新的订阅环。
func (s *Stream) closeOutputs() {
	if s.outputs == nil {
		return
	}
	s.trackMu.Lock()
	s.outputs.Close()
	s.trackMu.Unlock()
	s.closeRaw()
	for _, src := range s.sources() {
		s.reg.svc.Media.Unregister(src)
	}
}
