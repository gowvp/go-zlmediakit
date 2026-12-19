package rtmpmedia

import (
	"context"
	"log/slog"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// initOutputs 把推流器接到统一帧环上，RTMP 直通仍用原来的包环，避免重复封装。
func (s *Stream) initOutputs() {
	svc := s.reg.svc
	if svc.Hooks == nil && svc.HLS == nil && !s.option.EnableRTSP {
		return
	}
	cfg := s.cfg.Muxer
	cfg.Sink = s.cfg.Sink
	cfg.DirectReaders = s.mediaSrc.ReaderCount
	factories := map[media.OutputKind]media.OutputFactory{media.OutputHLS: svc.HLS}
	events := media.MuxerEvents{
		AllTrackReady: func([]media.Track) { s.outputReady.Store(true) },
		NoneReader:    s.onNoneReader,
		CloseSource:   func() bool { return s.mediaSrc.Close(false) },
	}
	s.outputs = media.NewMuxer(s.tuple, s.option, factories, cfg, events)
	s.outputs.SetOrigin(s)
	if s.option.EnableRTSP {
		s.rtspSrc = media.NewSource(media.SchemaRTSP, s.outputs.Tuple(), s.cfg.EnableVhost, nil)
		s.rtspSrc.SetOrigin(s)
		s.rtspSrc.SetAttachment(s.outputs)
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
	if src := s.rtspSrc; src != nil {
		if err := r.svc.Media.Register(src); err != nil {
			slog.Warn("登记 RTSP 流失败", "url", src.URL(), "err", err)
			return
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
	if s.rtspSrc != nil {
		s.reg.svc.Media.Unregister(s.rtspSrc)
	}
}
