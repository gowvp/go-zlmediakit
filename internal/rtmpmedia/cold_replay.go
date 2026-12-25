package rtmpmedia

import (
	"bytes"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// maxColdReplayBytes 只限制本次同步转封装工作量，不改变已有源帧环或直播缓存容量。
// 异常长/大的 GOP 仍按原先冷启动等待下一个关键帧。
const maxColdReplayBytes = 16 << 20

// supportsColdReplay 仅处理符合来源条件的 H264/H265 + AAC（或仅视频）。
func (m *Muxer) supportsColdReplay() bool {
	if m.vEnc == nil {
		return false
	}
	switch m.vEnc.Track().Codec() {
	case media.CodecH264, media.CodecH265:
	default:
		return false
	}
	return m.aEnc == nil || m.aEnc.Track().Codec() == media.CodecAAC
}

// bridgeRingState 读取真实环订阅数，不依赖异步人数通知状态。
func (s *Stream) bridgeRingState() (registered, hasReaders bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proxyRing == nil {
		return false, false
	}
	return true, s.proxyRing.Readers() > 0
}

// clearBridgeHistoryLocked 冷却时丢弃旧 RTMP 包和未完成 AU，不把上一热周期的尾帧重放给新读者。
// 调用方持有 trackMu。
func (s *Stream) clearBridgeHistoryLocked() {
	switch e := s.mux.vEnc.(type) {
	case *h264Encoder:
		e.merger = nalMerger{}
	case *h265Encoder:
		e.merger = nalMerger{}
	}
	s.clearCache()
	s.bridgeCold.Store(true)
}

// bridgeAdmitLocked 仅在真实读者存在时封装；首包登记沿用原逻辑。调用方持有 trackMu。
func (s *Stream) bridgeAdmitLocked() bool {
	if s.bridgeStopped.Load() {
		return false
	}
	registered, readers := s.bridgeRingState()
	if !registered || readers {
		s.bridgeCold.Store(false)
		return true
	}
	if !s.bridgeCold.Load() {
		s.clearBridgeHistoryLocked()
	}
	return false
}

// PreparePlayback 允许 RTMP 会话把编码配置与订阅在同一历史重放切点快照，然后在锁外网络发送。
func (s *Stream) PreparePlayback() (rtmp.PlaybackSnapshot, bool) {
	if s.bridgeParent == nil {
		return rtmp.PlaybackSnapshot{}, false
	}
	return s.subscribeFromHistory(true), true
}

// subscribeFromHistory 按父 frameMu -> trackMu -> 包环锁顺序完成一次冷重放，再原子接续实时帧。
// 已有读者时不会复制或重新封装历史。网络发送不持有这些锁。
func (s *Stream) subscribeFromHistory(headers bool) (start rtmp.PlaybackSnapshot) {
	s.withPlaybackHistory(headers, func() { start.Sub = s.subscribeDirect() }, func(meta any, hasMeta bool, configs []*rtmp.Packet) {
		start.Metadata, start.HasMetadata, start.Config = meta, hasMeta, configs
	})
	return
}

// PrepareSessionPlayback 为真实 RTMP 会话保留按需冷重放的原子快照，同时选择主动读取队列。
func (s *Stream) PrepareSessionPlayback() (rtmp.SessionPlaybackSnapshot, bool) {
	if s.bridgeParent == nil {
		return rtmp.SessionPlaybackSnapshot{}, false
	}
	return s.subscribeSessionFromHistory(true), true
}

// subscribeSessionFromHistory 和普通订阅共用历史/配置准备，仅在最终读者队列上不同。
func (s *Stream) subscribeSessionFromHistory(headers bool) (start rtmp.SessionPlaybackSnapshot) {
	s.withPlaybackHistory(headers, func() { start.Sub = s.subscribeSessionDirect() }, func(meta any, hasMeta bool, configs []*rtmp.Packet) {
		start.Metadata, start.HasMetadata, start.Config = meta, hasMeta, configs
	})
	return
}

// withPlaybackHistory 按父 frameMu -> trackMu -> 包环锁顺序完成冷重放与订阅切点。
func (s *Stream) withPlaybackHistory(headers bool, subscribe func(), prepare func(any, bool, []*rtmp.Packet)) {
	s.bridgeParent.WithFrameHistory(func(history func() []ring.Item[media.FrameRef]) {
		s.trackMu.Lock()
		defer s.trackMu.Unlock()
		_, active := s.bridgeRingState()
		if !active && !s.bridgeStopped.Load() {
			s.clearBridgeHistoryLocked()
			if headers && (s.bridgeAllowed == nil || s.bridgeAllowed()) {
				s.replayColdLocked(history())
			}
		}
		subscribe()
		if headers {
			meta, hasMeta := s.MetaData()
			var configs []*rtmp.Packet
			s.ConfigFrames(func(p *rtmp.Packet) { configs = append(configs, p) })
			prepare(meta, hasMeta, configs)
		}
	})
}

// replayColdLocked 只喂当前 RTMP 封包器，不经过父 Sink、时间戳修正、录像或其他输出。
// 不 flush 尚未完成的最后 AU；下一实时帧负责自然拼接并输出，只有已经生成的完整 RTMP 包立即写入环。
func (s *Stream) replayColdLocked(items []ring.Item[media.FrameRef]) {
	plan, ok := s.coldReplayRange(items)
	if !ok {
		return
	}
	if err := s.replayFramesLocked(items, plan); err != nil {
		s.clearBridgeHistoryLocked()
		return
	}
	s.mu.Lock()
	s.flushCacheLocked()
	s.mu.Unlock()
}

// coldReplayPlan 表示最近完整 IDR 的起点、首切片和下一 AU 的首切片。
type coldReplayPlan struct{ start, key, next int }

// coldReplayRange 查找最近真实随机访问帧及其配置，拒绝伪 key、半个 AU、配置变化和过大历史。
func (s *Stream) coldReplayRange(items []ring.Item[media.FrameRef]) (coldReplayPlan, bool) {
	if s.mux.vEnc == nil || !s.replayConfigMatches() {
		return coldReplayPlan{}, false
	}
	video := s.mux.vEnc.Track()
	key := -1
	for i := len(items) - 1; i >= 0; i-- {
		f := items[i].Data.Value()
		if f.TrackIndex() == media.TrackIndex(video) && f.Codec == video.Codec() && f.IsRandomAccess() {
			key = i
			break
		}
	}
	if key < 0 {
		return coldReplayPlan{}, false
	}
	dts := items[key].Data.Value().DTS
	start := key
	for start > 0 && items[start-1].Data.Value().DTS == dts {
		start--
	}
	next := nextReplayAU(items, key, video, dts)
	if next < 0 || !replayPrefixMatches(items[start:key], video) || !replayWithinLimit(items[start:]) || !s.replayParametersStable(items[start:]) {
		return coldReplayPlan{}, false
	}
	return coldReplayPlan{start, key, next}, true
}

// nextReplayAU 至少观察到下一 AU 的首切片，才证明历史 IDR 已完整。
func nextReplayAU(items []ring.Item[media.FrameRef], key int, video media.Track, dts uint64) int {
	for i := key + 1; i < len(items); i++ {
		f := items[i].Data.Value()
		if f.Codec == video.Codec() && f.TrackIndex() == media.TrackIndex(video) && f.DTS != dts && f.Decodable() {
			return i
		}
	}
	return -1
}

// replayFramesLocked 先封装确定完整的首 IDR AU，再输入所有其余帧。
// 否则合并器等下一视频 DTS 才发首 IDR 时，先进入包环的 AAC 会被关键帧开新 GOP 淘汰。
// 只 flush 已证明完整的首 AU；历史末尾的未知边界仍由实时输入完成。
func (s *Stream) replayFramesLocked(items []ring.Item[media.FrameRef], plan coldReplayPlan) error {
	dts := items[plan.key].Data.Value().DTS
	track := s.mux.vEnc.Track()
	isFirstVideo := func(i int, f media.Frame) bool {
		return i < plan.next && f.Codec == track.Codec() && f.TrackIndex() == media.TrackIndex(track) && f.DTS == dts
	}
	for i := plan.start; i < plan.next; i++ {
		f := items[i].Data.Value()
		if isFirstVideo(i, f) {
			if err := s.mux.OnFrame(f); err != nil {
				return err
			}
		}
	}
	s.mux.vEnc.Flush()
	for i := plan.start; i < len(items); i++ {
		f := items[i].Data.Value()
		if !isFirstVideo(i, f) {
			if err := s.mux.OnFrame(f); err != nil {
				return err
			}
		}
	}
	return nil
}

// replayPrefixMatches 检查原 IDR 前保存的全部参数集和当前轨道配置一致。
func replayPrefixMatches(prefix []ring.Item[media.FrameRef], video media.Track) bool {
	track, ok := video.(interface{ ConfigFrames() []media.Frame })
	if !ok {
		return false
	}
	expected := track.ConfigFrames()
	if len(expected) == 0 {
		return false
	}
	for _, it := range prefix {
		f := it.Data.Value()
		if f.Codec == video.Codec() && f.TrackIndex() == media.TrackIndex(video) && f.Decodable() {
			return false
		}
	}
	for _, cfg := range expected {
		found := false
		for _, it := range prefix {
			f := it.Data.Value()
			if f.Codec == video.Codec() && f.TrackIndex() == media.TrackIndex(video) && f.IsConfig() && bytes.Equal(f.Payload(), cfg.Payload()) {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// replayParametersStable 拒绝缓存期间发生的参数切换；仅已发布参数与全段历史一致才冷重放。
func (s *Stream) replayParametersStable(items []ring.Item[media.FrameRef]) bool {
	v := s.mux.vEnc.Track()
	withConfig, ok := v.(interface{ ConfigFrames() []media.Frame })
	if !ok {
		return false
	}
	configs := withConfig.ConfigFrames()
	var aac []byte
	if s.mux.aEnc != nil {
		audio, ok := s.mux.aEnc.Track().(*media.AACTrack)
		if !ok {
			return false
		}
		aac = audio.ExtraData()
	}
	for _, it := range items {
		f := it.Data.Value()
		if f.Codec == v.Codec() && f.TrackIndex() == media.TrackIndex(v) && f.IsConfig() {
			found := false
			for _, c := range configs {
				if bytes.Equal(c.Payload(), f.Payload()) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		if f.Codec == media.CodecAAC && len(aac) != 0 {
			cfg, err := media.MakeAACConfig(f.Data)
			if err != nil || !bytes.Equal(cfg, aac) {
				return false
			}
		}
	}
	return true
}

// replayWithinLimit 在物化任何载荷之前限制同步工作量。
func replayWithinLimit(items []ring.Item[media.FrameRef]) bool {
	total := 0
	for _, it := range items {
		n := it.Data.Value().Size()
		if n > maxColdReplayBytes-total {
			return false
		}
		total += n
	}
	return true
}

// replayConfigMatches 验证当前已发布 RTMP 序列头仍与源轨道匹配，编码参数变化时安全回退。
func (s *Stream) replayConfigMatches() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	video, ok := s.mux.vEnc.Track().(interface{ ExtraData() []byte })
	if !ok || !matchSequenceHeader(s.configs, rtmp.TypeVideo, 5, video.ExtraData()) {
		return false
	}
	if s.mux.aEnc == nil {
		return true
	}
	audio, ok := s.mux.aEnc.Track().(interface{ ExtraData() []byte })
	return ok && matchSequenceHeader(s.configs, rtmp.TypeAudio, 2, audio.ExtraData())
}

// matchSequenceHeader 比较同一编码的完整已发布序列头内容。
func matchSequenceHeader(configs []*rtmp.Packet, typ uint8, prefix int, extra []byte) bool {
	for _, c := range configs {
		if c.Type == typ && c.PayloadLen() > prefix && len(extra) > 0 && bytes.Equal(c.PayloadBytes()[prefix:], extra) {
			return true
		}
	}
	return false
}
