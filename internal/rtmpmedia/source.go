package rtmpmedia

import (
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// ByteCounter 接收一路流写入的字节数，用于码率统计；media.Source 就是它的一个实现，
// 在这里按使用方定义成小接口，是为了不让本包依赖媒体源的其它能力。
type ByteCounter interface {
	// AddBytes 记下一类轨道新写入的字节数。
	AddBytes(t media.TrackType, n uint64)
}

// Stream 是一路 RTMP 媒体源：元数据、配置帧缓存、GOP 环与可选的解复用/复用桥接。
type Stream struct {
	reg          *Registry
	key          string
	cfg          Config
	mu           sync.Mutex
	meta         any
	hasMeta      bool
	haveVideo    bool
	recreateMeta bool

	configs []*rtmp.Packet

	proxyRing *ring.Ring[*rtmp.Packet]
	demux     *Demuxer
	mux       *Muxer
	allReady  bool

	registered bool
	owned      bool
	release    *time.Timer

	pendingMetaRing bool // 元数据已重建但环尚未建立，待首个关键帧入环后补写 onMetaData

	pktCache rtmpPacketCache // 入环前的合并写缓冲，与官方 PacketCache 一致
	counter  ByteCounter     // 写入字节数的统计出口，没接线时为 nil

	stamps     map[media.TrackType]*media.Stamp
	stampOrder []media.TrackType
}

// newStream 创建未登记的流对象，由登记表在 publish 时复用或新建。
func newStream(reg *Registry, key string, cfg Config) *Stream {
	s := &Stream{
		reg:    reg,
		key:    key,
		cfg:    cfg,
		stamps: make(map[media.TrackType]*media.Stamp),
	}
	s.mux = NewMuxer(cfg, s.onMuxPacket)
	s.demux = NewDemuxer(cfg, s, time.Now)
	return s
}

// OnTrack 实现 FrameSink，登记轨道并初始化相对时间戳修正器。
func (s *Stream) OnTrack(t media.Track) {
	typ := t.Codec().TrackType()
	if _, ok := s.stamps[typ]; !ok {
		s.stamps[typ] = media.NewStamp()
		s.stampOrder = append(s.stampOrder, typ)
	}
	s.mux.OnTrack(t)
}

// OnFrame 实现 FrameSink，在重封装模式下按相对增量修正时间戳后送入复用器。
func (s *Stream) OnFrame(f media.Frame) error {
	if !s.cfg.DirectProxy {
		if st := s.stamps[f.Codec.TrackType()]; st != nil {
			pts := int64(f.PTS)
			if pts == 0 {
				pts = int64(f.DTS)
			}
			dts, ptsOut := st.Revise(int64(f.DTS), pts, false)
			f.DTS, f.PTS = uint64(dts), uint64(ptsOut)
		}
	}
	return s.mux.OnFrame(f)
}

// OnTracksDone 实现 FrameSink；须先标记轨道就绪再让复用器发配置包，避免 onMuxPacket 持锁时回调 markAllTrackReady 死锁。
func (s *Stream) OnTracksDone() {
	if len(s.stampOrder) >= 2 {
		first := s.stamps[s.stampOrder[0]]
		for _, typ := range s.stampOrder[1:] {
			s.stamps[typ].SyncTo(first, 3)
		}
	}
	s.mu.Lock()
	if !s.allReady {
		s.allReady = true
		if s.recreateMeta || !s.cfg.DirectProxy {
			s.rebuildMetaLocked()
		}
	}
	s.mu.Unlock()
	s.mux.OnTracksDone()
	s.mu.Lock()
	if !s.cfg.DirectProxy && s.allReady {
		s.setMetaLocked(s.mux.Metadata())
	}
	s.mu.Unlock()
}

// setMetaLocked 换上新的 onMetaData，并像官方 RtmpMediaSource::setMetaData 那样让「有视频」标志跟着元数据走：
// 有 videocodecid 键且不是 null 就算有视频（数值 0、空串也算），否则变回没有；调用方须持有 s.mu。
// 这个标志决定环里的缓存怎么裁剪（见 writeBatchToRingLocked），所以必须和元数据同步更新。
func (s *Stream) setMetaLocked(meta any) {
	s.meta, s.hasMeta = meta, true
	m, err := amfObject(meta)
	if err != nil {
		s.haveVideo = false
		return
	}
	v, ok := m["videocodecid"]
	s.haveVideo = ok && v != nil
}

// SetMetaData 保存元数据；环已建立时重新登记并下发 onMetaData，与官方 RtmpMediaSource 一致。
func (s *Stream) SetMetaData(meta any) error {
	titled, err := withTitle(meta)
	if err != nil {
		return err
	}
	if !s.cfg.DirectProxy {
		titled = ensureStandardMetaFields(titled)
	}
	if !s.demux.LoadMetaData(titled) {
		s.mu.Lock()
		s.recreateMeta = true
		s.mu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.cfg.DirectProxy && s.allReady {
		s.setMetaLocked(s.mux.Metadata())
	} else {
		s.setMetaLocked(titled)
	}
	if s.proxyRing != nil {
		s.reg.register(s)
		s.cachePacketLocked(rtmp.NewDataPacket(rtmp.EncodeAMF0("onMetaData", titled)))
	}
	return nil
}

// WritePacket 写入推流端音视频包；直通模式写环，非直通走解复用再经复用器回到环。
// 允许超长：需要分支处理音视频门控、直通代理与转协议解复用及配置包重发流程。
func (s *Stream) WritePacket(pkt *rtmp.Packet) error {
	s.mu.Lock()
	if pkt.Type == rtmp.TypeVideo {
		s.haveVideo = true
	}
	if pkt.IsConfigFrame() && s.cfg.DirectProxy {
		s.addConfig(pkt)
	}
	skipProxy := pkt.IsConfigFrame() && s.proxyRing == nil && s.cfg.DirectProxy
	needDemux := !s.allReady || !s.cfg.DirectProxy
	if s.cfg.DirectProxy && pkt.Type == rtmp.TypeVideo && len(pkt.Payload) > 0 && pkt.Payload[0]&0x80 != 0 {
		needDemux = true
	}
	directProxy := s.cfg.DirectProxy
	s.mu.Unlock()

	if skipProxy {
		if needDemux {
			if err := s.demux.InputRtmp(pkt); err != nil {
				return err
			}
			s.afterDemux()
		}
		s.mu.Lock()
		s.countPacketLocked(pkt)
		s.mu.Unlock()
		return nil
	}
	if err := s.guardAACPacket(pkt); err != nil {
		return err
	}
	if needDemux {
		if err := s.demux.InputRtmp(pkt); err != nil {
			return err
		}
		if !directProxy && pkt.IsConfigFrame() {
			if pkt.Type == rtmp.TypeVideo && pkt.Timestamp > 0 {
				s.mu.Lock()
				if st := s.stamps[media.TrackVideo]; st != nil {
					st.Reset()
					st.SetRelativeStamp(1)
				}
				s.mu.Unlock()
			}
			s.mux.RemakeConfig(pkt.Type)
		}
		s.afterDemux()
	}
	if directProxy {
		return s.onProxyWrite(pkt)
	}
	return nil
}

// guardAACPacket 在 AAC 裸帧且尚无 AAC 配置帧时返回错误，与官方 CHECK(ready()) 推流断开行为一致。
func (s *Stream) guardAACPacket(pkt *rtmp.Packet) error {
	if pkt.Type != rtmp.TypeAudio || isConfigPayload(rtmp.TypeAudio, pkt.Payload) {
		return nil
	}
	if rtmpAudioCodecID(pkt.Payload) != rtmpCodecAAC || len(pkt.Payload) < 2 || pkt.Payload[1] != rtmpAACRaw {
		return nil
	}
	s.mu.Lock()
	hasAACCfg := false
	for _, c := range s.configs {
		if c.Type == rtmp.TypeAudio {
			hasAACCfg = true
			break
		}
	}
	s.mu.Unlock()
	if hasAACCfg {
		return nil
	}
	return media.ErrAACNotReady
}

// afterDemux 在解复用回调结束后，根据轨道信息刷新内部元数据。
func (s *Stream) afterDemux() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recreateMeta && s.allReady {
		s.rebuildMetaLocked()
	}
}

// onProxyWrite 直通模式下把原始 RTMP 包写入 GOP 环；调用方不得持有 s.mu。
func (s *Stream) onProxyWrite(pkt *rtmp.Packet) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.countPacketLocked(pkt)
	if pkt.IsConfigFrame() && s.proxyRing == nil {
		return nil
	}
	s.cachePacketLocked(pkt)
	if pkt.IsVideoKeyFrame() && s.pendingMetaRing {
		s.pendingMetaRing = false
		s.writeMetaToRingLocked()
	}
	return nil
}

// onMuxPacket 重新封装模式下把复用器输出写入环；由 mux 在推流 goroutine 里回调。
func (s *Stream) onMuxPacket(pkt *rtmp.Packet) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.DirectProxy {
		return
	}
	s.countPacketLocked(pkt)
	if pkt.IsConfigFrame() {
		s.addConfig(pkt)
		return
	}
	s.cachePacketLocked(pkt)
}

// SetByteCounter 接上写入字节数的统计出口（传 nil 表示不统计）。之后每个进入这一路流的音视频包都会按载荷长度计数，
// 直通模式数推流端的原始包，重新封装模式数复用器的输出，和官方 RtmpMediaSource::onWrite 累计流量的位置一致。
func (s *Stream) SetByteCounter(c ByteCounter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counter = c
}

// countPacketLocked 把一个音视频包的载荷长度记进统计出口；调用方须持有 s.mu。
// 官方按「视频、其余算音频」统计，这里同样，数据包（onMetaData 等）不是媒体包，不在此路径上。
func (s *Stream) countPacketLocked(pkt *rtmp.Packet) {
	if s.counter == nil {
		return
	}
	typ := media.TrackAudio
	if pkt.Type == rtmp.TypeVideo {
		typ = media.TrackVideo
	}
	s.counter.AddBytes(typ, uint64(len(pkt.Payload)))
}

// cachePacketLocked 经合并写缓冲把包写入环；调用方须持有 s.mu。
func (s *Stream) cachePacketLocked(pkt *rtmp.Packet) {
	flush, keyPos := s.pktCache.inputPacket(pkt)
	s.writeBatchToRingLocked(flush, keyPos)
}

// writeBatchToRingLocked 把一批缓冲包写入 GOP 环；与官方 onFlush 里 key_pos 语义一致。
func (s *Stream) writeBatchToRingLocked(pkts []*rtmp.Packet, keyPos bool) {
	if len(pkts) == 0 {
		return
	}
	if s.proxyRing == nil {
		s.proxyRing = ring.New[*rtmp.Packet](s.cfg.ringCap(), ring.DefaultMaxGop, nil)
		if s.hasMeta {
			s.reg.register(s)
		}
	}
	ringKey := keyPos
	if !s.haveVideo {
		ringKey = true
	}
	for i, pkt := range pkts {
		k := ringKey && i == 0
		if s.haveVideo && pkt.Type != rtmp.TypeVideo {
			k = false
		}
		s.proxyRing.Write(pkt, k)
	}
}

// addConfig 保存配置帧：同类型后来的包替换先前的，调用方须持有 s.mu。
func (s *Stream) addConfig(pkt *rtmp.Packet) {
	for i, c := range s.configs {
		if c.Type == pkt.Type {
			s.configs[i] = pkt
			return
		}
	}
	s.configs = append(s.configs, pkt)
}

// MetaData 实现 rtmp.Source。
func (s *Stream) MetaData() (any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.cfg.DirectProxy && s.hasMeta {
		s.mux.EnsureMuteTrack()
		return metaForRing(s), true
	}
	if s.hasMeta {
		return s.meta, true
	}
	return nil, false
}

// ConfigFrames 回调配置帧：直通模式按入队逆序（与官方 map 在直推场景下一致），转协议模式先发视频再发音频。
func (s *Stream) ConfigFrames(fn func(*rtmp.Packet)) {
	s.mu.Lock()
	if !s.cfg.DirectProxy {
		s.mux.EnsureMuteTrack()
	}
	frames := append([]*rtmp.Packet(nil), s.configs...)
	direct := s.cfg.DirectProxy
	s.mu.Unlock()
	if direct {
		for i := len(frames) - 1; i >= 0; i-- {
			fn(frames[i])
		}
		return
	}
	var videoCfg, audioCfg *rtmp.Packet
	for _, c := range frames {
		switch c.Type {
		case rtmp.TypeVideo:
			videoCfg = c
		case rtmp.TypeAudio:
			audioCfg = c
		}
	}
	if videoCfg != nil {
		fn(videoCfg)
	}
	if audioCfg != nil {
		fn(audioCfg)
	}
}

// Subscribe 实现 rtmp.Source。
func (s *Stream) Subscribe() rtmp.Subscription {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proxyRing == nil {
		s.proxyRing = ring.New[*rtmp.Packet](s.cfg.ringCap(), ring.DefaultMaxGop, nil)
	}
	return s.proxyRing.Subscribe(ring.SubOptions{})
}

// ContinuePush 返回续推保留时长。
func (s *Stream) ContinuePush() time.Duration {
	return time.Duration(s.cfg.ContinuePushMS) * time.Millisecond
}

// Stop 结束推流，hold>0 时保留流等待续推。
func (s *Stream) Stop(hold time.Duration) {
	s.mu.Lock()
	reg := s.reg
	s.owned = false
	s.mu.Unlock()
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if hold <= 0 {
		reg.dropLocked(s)
		return
	}
	s.release = time.AfterFunc(hold, func() {
		reg.mu.Lock()
		defer reg.mu.Unlock()
		if !s.owned {
			reg.dropLocked(s)
		}
	})
}

// rebuildMetaLocked 用当前轨道参数重建 onMetaData；调用方须持有 s.mu。
// 直通模式只在推流端元数据上补轨道字段，不加默认的 duration、fileSize；
// 重新封装模式才按官方的标题元数据补这两个默认值。
func (s *Stream) rebuildMetaLocked() {
	meta := map[string]any{}
	if !s.cfg.DirectProxy {
		meta["duration"], meta["fileSize"] = 0.0, 0.0
	}
	if m, err := amfObject(s.meta); err == nil {
		for k, v := range m {
			meta[k] = v
		}
	}
	for _, t := range s.demux.Tracks() {
		addTrackToMeta(meta, t, s.cfg.Enhanced)
	}
	obj := rtmp.Object{}
	for k, v := range meta {
		obj[k] = v
	}
	titled, err := withTitle(obj)
	if err != nil {
		return
	}
	s.setMetaLocked(titled)
	s.recreateMeta = false
	if s.proxyRing != nil {
		s.writeMetaToRingLocked()
	} else {
		s.pendingMetaRing = true
	}
}

// writeMetaToRingLocked 把合并轨道后的 onMetaData 写入环；调用方须持有 s.mu。
func (s *Stream) writeMetaToRingLocked() {
	if s.proxyRing == nil || !s.hasMeta {
		return
	}
	s.cachePacketLocked(rtmp.NewDataPacket(rtmp.EncodeAMF0("onMetaData", metaForRing(s))))
}
