package rtmpmedia

import (
	"fmt"
	"sync"
	"sync/atomic"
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
	playback     Playback
	reg          *Registry
	key          string
	pullURL      string                                        // 代理和点播填写上游地址或文件路径。
	loss         atomic.Pointer[func(media.TrackType) float32] // 代理拉流端提供的丢包率统计，没有时为空。
	cfg          Config
	mu           sync.Mutex
	meta         any
	hasMeta      bool
	haveVideo    bool
	recreateMeta bool

	configs []*rtmp.Packet
	players []media.Player

	demand        *media.Demand // 只有帧转 RTMP 时按订阅人数决定是否继续封包。
	proxyRing     *ring.Ring[*rtmp.Packet]
	demux         *Demuxer
	probe         *media.Sink // 只有纯直通需要在首帧就绪后停止解包，按媒体源表的轨道等待配置判断
	startup       *media.Sink // VPx 双轨重封装必须先等两路首帧，再按轨道回放
	startupErr    error       // Sink 同步回调产生的写入错误由 OnFrame 交回推流端
	mux           *Muxer
	outputs       *media.Muxer // 转协议复用器与 RTMP 直通共用一次解包。
	outputSources []*media.Source
	outputReady   atomic.Bool // Sink 回调时还持有轨道锁，释放后再登记。
	allReady      bool

	// 下面这组登记状态由 Registry.mu 保护（不是 s.mu），见 Registry 的锁规则。
	registered bool
	owned      bool
	dead       bool // 已经被注销，之后不会再登记
	release    *time.Timer
	tuple      media.MediaTuple     // 流在全局媒体源表里的名字，来自第一个推流连接的地址；创建时设好，之后只读
	option     media.ProtocolOption // 第一个推流连接鉴权后拿到的转协议选项；创建时设好，之后只读
	sock       *media.SockInfo      // 当前推流连接的两端地址
	peerClose  func()               // 让当前推流连接以「主动关闭」结束
	mediaSrc   *media.Source        // 创建推流时绑定，登记前和关流后也用同一对象统计订阅变化，没有全局表时为空

	announcePending atomic.Bool // 刚登记过、还没登记到全局媒体源表和唤醒播放连接
	lost            atomic.Bool // 登记时发现同名流已被别的推流连接抢先登记，这一路被淘汰；之后的写入都返回 errSourceExists，推流连接随之断开

	// trackMu 保护轨道内容；写入时先拿它再拿 mu，登记回调前必须释放，允许回调立即读轨道。
	trackMu sync.Mutex
	tracks  []media.Track    // 解复用识别出的轨道，按出现顺序，由 s.mu 保护
	mute    *media.MuteAudio // 没有音频、开着 add_mute_audio 时补的静音 AAC，没补时为 nil；只在推流 goroutine 里写（OnTracksDone），读 Tracks 时由 s.mu 保护

	pendingMetaRing bool // 缺省元数据已重建，待音视频首帧齐备后补写 onMetaData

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
	if s.outputs != nil && !s.outputs.Sink().AddTrack(t) {
		return
	}
	if s.outputs == nil && s.cfg.DirectProxy && !s.cfg.ProtocolDemux && !convertsToOtherProtocols(s.option) && s.reg.svc.Media != nil {
		if s.probe == nil {
			cfg := s.cfg.Sink
			cfg.EnableAudio = s.option.EnableAudio
			s.probe = media.NewSink(cfg, media.SinkHandler{}, nil)
			s.probe.SetMuteAudio(false) // Stream 统一补静音，这里只等待原始轨道。
		}
		if !s.probe.AddTrack(t) {
			return
		}
	}
	s.mu.Lock()
	s.tracks = append(s.tracks, t)
	s.mu.Unlock()
	s.mux.OnTrack(t)
}

// OnFrame 实现 FrameSink，在重封装模式下按相对增量修正时间戳后送入复用器。
func (s *Stream) OnFrame(f media.Frame) error {
	if s.outputs != nil {
		if err := s.outputs.Sink().InputDecodedFrame(f); err != nil {
			return err
		}
	}
	if s.probe != nil {
		return s.probe.InputDecodedFrame(f)
	}
	if s.startup != nil {
		if err := s.startup.InputDecodedFrame(f); err != nil {
			return err
		}
		if s.startup.AllTrackReady() {
			s.startup = nil
		}
		return s.startupErr
	}
	return s.forwardFrame(f)
}

// forwardFrame 在轨道就绪后修正时间戳，确保缓存回放与实时数据的时间基准相同。
func (s *Stream) forwardFrame(f media.Frame) error {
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
	err := s.mux.OnFrame(f)
	if s.mute != nil && f.Codec.TrackType() == media.TrackVideo {
		// 静音音轨自己维护统计，每次最多补一帧；进复用器和探测的静音帧由媒体层的 Sink 补出，这里不再重复收集。
		s.mute.Feed(f.DTS)
	}
	return err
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
		s.addMuteAudioLocked()
		if s.recreateMeta || !s.cfg.DirectProxy {
			s.rebuildMetaLocked()
		}
	}
	s.mu.Unlock()
	s.mux.OnTracksDone()
	if _, ok := s.mux.vEnc.(*vpxEncoder); ok && !s.cfg.DirectProxy && s.option.EnableAudio && len(s.tracks) == 2 {
		s.waitVPxTracks()
	}
	s.mu.Lock()
	if !s.cfg.DirectProxy && s.allReady {
		s.setMetaLocked(s.mux.Metadata())
	}
	s.mu.Unlock()
}

// waitVPxTracks 复用媒体层的首帧等待与反向回放顺序，避免按网络到达顺序发包导致 GOP 缓存多出音频帧。
// 只在解复用器已经登记一条视频和一条音频时调用，最多加入两条轨道。
func (s *Stream) waitVPxTracks() {
	cfg := s.cfg.Sink
	cfg.EnableAudio = s.option.EnableAudio
	s.startup = media.NewSink(cfg, media.SinkHandler{
		OnAllTrackReady: func([]media.Track) {
			// 传统扩展配置包以普通关键包入环，轨道就绪时还需要广播最终的元数据。
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.proxyRing != nil {
				s.writeMetaToRingLocked(metaForRing(s))
			}
		},
		OnFrame: func(f media.Frame) {
			if s.startupErr == nil {
				s.startupErr = s.forwardFrame(f)
			}
		},
	}, nil)
	s.startup.SetMuteAudio(false)
	for _, tr := range s.tracks {
		s.startup.AddTrack(tr)
	}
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
// 这次调用让流刚好登记的话，在释放锁之后接着登记到全局媒体源表并唤醒等流的播放连接；
// 登记时发现同名流已被别的推流连接抢先登记的话，返回 errSourceExists，让推流连接断开。
func (s *Stream) SetMetaData(meta any) error {
	err := s.setMetaData(meta)
	s.reg.announce(s)
	if err == nil {
		err = s.lostErr()
	}
	return err
}

// lostErr 返回这一路推流登记失败（同名流已被别的推流连接抢先登记）的错误，没有失败时为空。
// 用原子标记判断，因为每个媒体包写入之后都要查一次，不能每次都去抢登记表的锁。
func (s *Stream) lostErr() error {
	if !s.lost.Load() {
		return nil
	}
	return fmt.Errorf("%w: rtmp://%s", errSourceExists, s.key)
}

// setMetaData 是 SetMetaData 持锁部分的实现。
func (s *Stream) setMetaData(meta any) error {
	s.trackMu.Lock()
	defer s.trackMu.Unlock()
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
	} else if s.outputs != nil {
		if err := s.outputs.Sink().AddTrackCompleted(); err != nil {
			return err
		}
	} else if s.probe != nil {
		if err := s.probe.AddTrackCompleted(); err != nil {
			return err
		}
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
		s.pendingMetaRing = false
		s.writeMetaToRingLocked(titled)
	}
	return nil
}

// WritePacket 写入推流端音视频包；直通模式写环，非直通走解复用再经复用器回到环。
// 这次调用让流刚好登记的话，在释放锁之后接着登记到全局媒体源表并唤醒等流的播放连接；
// 登记时发现同名流已被别的推流连接抢先登记的话，返回 errSourceExists，让推流连接断开。
func (s *Stream) WritePacket(pkt *rtmp.Packet) error {
	err := s.writePacket(pkt)
	s.reg.announce(s)
	if err == nil {
		err = s.lostErr()
	}
	return err
}

// writePacket 是 WritePacket 的实现。
// 允许超长：需要分支处理音视频门控、直通代理与转协议解复用及配置包重发流程。
func (s *Stream) writePacket(pkt *rtmp.Packet) error {
	s.trackMu.Lock()
	defer s.trackMu.Unlock()
	s.mu.Lock()
	if pkt.Type == rtmp.TypeVideo {
		s.haveVideo = true
	}
	if pkt.IsConfigFrame() && s.cfg.DirectProxy {
		s.addConfig(pkt)
	}
	skipProxy := pkt.IsConfigFrame() && s.proxyRing == nil && s.cfg.DirectProxy
	// 元数据只声明了有哪些轨道，纯直通也要继续解析配置帧才能得到实际宽高和采样率。
	needDemux := pkt.IsConfigFrame() || !s.allReady || !s.cfg.DirectProxy || s.cfg.ProtocolDemux || convertsToOtherProtocols(s.option)
	if s.probe != nil {
		needDemux = !s.probe.AllTrackReady()
	} else if s.outputs != nil && s.cfg.DirectProxy && !s.cfg.ProtocolDemux && !convertsToOtherProtocols(s.option) {
		needDemux = !s.outputs.Sink().AllTrackReady()
	} else if s.cfg.DirectProxy && pkt.Type == rtmp.TypeVideo && len(pkt.Payload) > 0 && pkt.Payload[0]&0x80 != 0 {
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
	if !s.cfg.DirectProxy || !s.pendingMetaRing || s.proxyRing == nil {
		return
	}
	// 官方在音视频首帧都到齐后才广播重建的元数据。这里只检查尚未补发的流，最多两条轨道。
	for _, track := range s.tracks {
		if track.Info().Frames == 0 {
			return
		}
	}
	s.pendingMetaRing = false
	s.writeMetaToRingLocked(metaForRing(s))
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
	return nil
}

// onMuxPacket 重新封装模式下把复用器输出写入环；由 mux 在推流 goroutine 里回调。
func (s *Stream) onMuxPacket(pkt *rtmp.Packet) {
	if !s.cfg.DirectProxy {
		s.writeMuxPacket(pkt)
	}
}

// writeMuxPacket 把已封装的包直接写入播放缓存，避免将转协议产生的包再次解包。
func (s *Stream) writeMuxPacket(pkt *rtmp.Packet) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.countPacketLocked(pkt)
	if pkt.IsConfigFrame() {
		s.addConfig(pkt)
		return
	}
	s.cachePacketLocked(pkt)
}

// SetByteCounter 接上写入字节数的统计出口（传 nil 表示不统计）。之后写入这一路流的音视频包和实际广播的元数据都按载荷长度计数，
// 直通模式数推流端的原始包，重新封装模式数复用器的输出，和官方 RtmpMediaSource::onWrite 累计流量的位置一致。
func (s *Stream) SetByteCounter(c ByteCounter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counter = c
}

// countPacketLocked 把一个写入包的载荷长度记进统计出口；调用方须持有 s.mu。
// 官方按「视频、其余算音频」统计，这里同样，因此实际写入的 onMetaData 计入音频一侧。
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
	s.ensureRingLocked()
	flush, keyPos := s.pktCache.inputPacket(pkt, s.mergeWriteMS())
	s.writeBatchToRingLocked(flush, keyPos)
}

// ensureRingLocked 在第一个包进缓冲时就建好 GOP 环，并在元数据已到时登记这路流，和官方 onWrite 先建环再入缓冲的顺序一致；
// 这样开了合并写，播放端也不必等第一批刷出才能找到流。调用方须持有 s.mu。
func (s *Stream) ensureRingLocked() {
	if s.proxyRing != nil {
		return
	}
	s.proxyRing = ring.New[*rtmp.Packet](s.cfg.ringCap(), ring.DefaultMaxGop, s.onReaders)
	if s.hasMeta {
		s.reg.register(s)
	}
}

// mergeWriteMS 重新取一次当前的 general.mergeWriteMS，让热加载对已在推的流立即生效。
func (s *Stream) mergeWriteMS() int {
	return s.reg.cfg().MergeWriteMS
}

// flushCacheLocked 把合并写缓冲里还没发出的包写进环，关环之前调用，保证尾包不丢；环还没建立时缓冲里的包无人可读，直接丢弃。
// 调用方须持有 s.mu。
func (s *Stream) flushCacheLocked() {
	pkts, keyPos := s.pktCache.flush()
	if s.proxyRing != nil {
		s.writeBatchToRingLocked(pkts, keyPos)
	}
}

// clearCache 同时清掉合并写缓冲和 GOP 环，和官方 clearCache 一样，让下一批观众从新的关键帧开始。
func (s *Stream) clearCache() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pktCache.clear()
	if s.proxyRing != nil {
		s.proxyRing.ClearCache()
	}
}

// writeBatchToRingLocked 把一批缓冲包写入 GOP 环；与官方 onFlush 里 key_pos 语义一致。
func (s *Stream) writeBatchToRingLocked(pkts []*rtmp.Packet, keyPos bool) {
	if len(pkts) == 0 {
		return
	}
	s.ensureRingLocked()
	// 和 RtmpMediaSource::onFlush 一样按批占用环容量，纯音频只保留最新的一批。
	s.proxyRing.WriteBatch(pkts, keyPos || !s.haveVideo)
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

// onReaders 按环的事件顺序同步观看人数。初始回调为零，之后每次订阅、退出、慢客户端被摘掉或关环都只变动一人。
func (s *Stream) onReaders(n int) {
	if s.demand != nil {
		s.demand.OnReaderChanged(n)
	}
	src := s.mediaSrc
	if src == nil {
		return
	}
	switch current := src.ReaderCount(); {
	case n > current:
		src.AddReader()
	case n < current:
		src.RemoveReader()
	}
}

// Subscribe 实现 rtmp.Source。
func (s *Stream) Subscribe() rtmp.Subscription {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proxyRing == nil {
		s.proxyRing = ring.New[*rtmp.Packet](s.cfg.ringCap(), ring.DefaultMaxGop, s.onReaders)
	}
	return s.proxyRing.Subscribe(ring.SubOptions{})
}

// Stop 结束推流连接。hold 大于 0 且流已经登记时，流再保留这么长时间等待同一个推流器接管，到时没人接管就注销；
// hold 为 0 时立即注销。从没登记过的流没人看得到、也没人能接管，不需要保留。
func (s *Stream) Stop(hold time.Duration) {
	r := s.reg
	r.mu.Lock()
	s.owned = false
	if hold > 0 && s.registered {
		s.release = time.AfterFunc(hold, func() { r.dropIfIdle(s) })
		r.mu.Unlock()
		return
	}
	ms := r.dropLocked(s)
	r.mu.Unlock()
	r.finishDrop(s, ms)
}

// closeRing 关闭 GOP 环，订阅它的播放连接随之结束；环还没建立时什么也不做。
func (s *Stream) closeRing() {
	s.mu.Lock()
	s.flushCacheLocked()
	r := s.proxyRing
	s.mu.Unlock()
	if r != nil {
		r.Close()
	}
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
	if s.cfg.DirectProxy {
		s.pendingMetaRing = true
	} else if s.proxyRing != nil {
		s.writeMetaToRingLocked(metaForRing(s))
	}
}

// writeMetaToRingLocked 仅对已经有环、需要广播的元数据计数，初始缓存不算一次写入。调用方须持有 s.mu。
func (s *Stream) writeMetaToRingLocked(meta any) {
	if s.proxyRing == nil || !s.hasMeta {
		return
	}
	pkt := rtmp.NewDataPacket(rtmp.EncodeAMF0("onMetaData", meta))
	s.countPacketLocked(pkt)
	s.cachePacketLocked(pkt)
}
