package rtspserver

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// live 保存播放描述。原生推流共享原始 RTP 环，跨协议播放按会话保存打包器。
type live struct {
	pub     *publication
	remux   bool
	sdpMu   sync.RWMutex // 保护 sdp 的并发访问
	sdp     string
	tracks  []*rtsp.SDPTrack
	packets *ring.Ring[*rtp.Packet]
	// cache 是原生推流入环前的合并写缓冲。
	cache  packetCache
	latest [2]atomic.Pointer[rtp.Packet]
	ssrc   [2]uint32
	encode [2]func(media.Frame) []*rtp.Packet
	// encodeFlush 是视频打包器的冲出函数，把攒着的最后一个接入单元立刻发出；音频打包器不攒包，为空。
	encodeFlush [2]func() []*rtp.Packet
}

// SDP 返回当前播放描述，线程安全。
func (l *live) SDP() string {
	l.sdpMu.RLock()
	defer l.sdpMu.RUnlock()
	return l.sdp
}

// announce 先验证 SDP 并为每个媒体段准备接收轨道，避免重复发布覆盖已有流。
func (s *session) announce(r *rtsp.Request) error {
	src := s.srv.cfg.Media.Find(media.SchemaRTSP, s.info.Vhost, s.info.App, s.info.Stream)
	var previous *live
	if src != nil {
		previous, _ = src.Attachment().(*live)
		if previous == nil || previous.pub == nil || !previous.pub.waiting() {
			return s.reject(r, "406 Not Acceptable", "Already publishing.")
		}
	}
	tracks := rtsp.ParseSDP(string(r.Body)).AvailableTracks()
	if len(tracks) == 0 {
		return s.reject(r, "403 Forbidden", "sdp中无有效track")
	}
	s.stream = &live{tracks: tracks, sdp: rtsp.LiveSDP(tracks)}
	s.initTracks()
	for _, tr := range s.tracks {
		if err := tr.initReceiver(s); err != nil {
			return err
		}
	}
	if previous != nil && !previous.pub.resume(s, src, previous) {
		return s.reject(r, "406 Not Acceptable", "Already publishing.")
	}
	return s.ok(r, nil)
}

// initTracks 将 control 转成绝对地址，推流和播放各自保留协商结果。
func (s *session) initTracks() {
	s.id = rtsp.MakeNonce()[:12]
	for _, desc := range s.stream.tracks {
		url := desc.Control
		if !strings.Contains(url, "://") {
			url = strings.TrimSuffix(s.base, "/") + "/" + url
		}
		tr := &transport{desc: desc, url: url}
		if s.publisher {
			tr.reports.recv = rtp.NewRecvContext(nil)
			tr.reports.last = time.Now()
		} else {
			tr.reports.send = rtp.NewSendContext(nil)
		}
		s.tracks = append(s.tracks, tr)
	}
}

// record 只有所有轨道完成协商后才允许接收，注册表原子检查同名推流。
func (s *session) record(r *rtsp.Request) error {
	if !s.publisher || s.recording {
		return s.reject(r, "454 Session Not Found", "")
	}
	var urls []string
	for _, tr := range s.tracks {
		if !tr.ready {
			return errors.New("RTSP 轨道尚未 SETUP")
		}
		urls = append(urls, "url="+tr.url)
	}
	if s.source == nil {
		if err := s.publish(); err != nil {
			s.srv.log.Debug("RTSP 登记失败", "err", err)
			return s.reject(r, "406 Not Acceptable", "Already publishing.")
		}
	}
	s.recording = true
	for _, tr := range s.tracks {
		if tr.udp != nil {
			s.workers.Go(func() { s.readUDP(tr) })
		}
	}
	if err := s.ok(r, headers{{"RTP-Info", strings.Join(urls, ",")}}); err != nil {
		return err
	}
	if n := len(s.tracks); n > 0 && s.tracks[n-1].udp == nil {
		s.setSocketFlags()
	}
	return nil
}

// receiver 只由这条轨道的接收协程写入，查询使用独立的统计快照。
type receiver struct {
	input *rtp.Track
	track media.Track
	video interface {
		Input(*rtp.Packet) ([]media.Frame, bool)
		GOPDropped() bool
	}
	audio        *rtp.AACDecoder
	extra        func(*rtp.Packet) []media.Frame
	audioSeq     uint16
	haveAudioSeq bool
	mpaParsed    bool
	err          error
	mu           sync.Mutex
	info         media.TrackInfo
}

// initReceiver 复用 RTP 排序器，只有解包后的帧才进入媒体轨道。
func (tr *transport) initReceiver(s *session) error {
	info, ok, err := tr.desc.TrackInfo()
	if err != nil {
		return err
	}
	rec := &receiver{input: rtp.NewTrack(s.srv.cfg.MaxRTPSize, nil), info: info}
	tr.rec = rec
	rec.input.SetPayloadType(uint8(tr.desc.PT))
	rec.input.OnSorted = func(p *rtp.Packet) { rec.forward(s, p) }
	if !ok {
		return nil
	}
	rec.extra = extraDecoder(info.CodecID)
	rec.track, err = tr.newTrack()
	switch info.CodecID {
	case media.CodecH264:
		rec.video = rtp.NewOwnedH264Decoder()
	case media.CodecH265:
		rec.video = rtp.NewOwnedH265Decoder()
	case media.CodecAAC:
		rec.audio = rtp.NewAACDecoder()
	}
	return err
}

// receive 先校验 RTP 长度、版本、负载类型和 SSRC，再由排序回调转发。
func (s *session) receive(tr *transport, data []byte) error {
	return s.receiveRTP(tr, data, nil)
}

// receiveRTP 按原校验与RTCP统计处理RTP，独占交织帧可以省掉再次复制。
func (s *session) receiveRTP(tr *transport, data, owned []byte) error {
	rec := tr.rec
	rate := tr.desc.SampleRate
	if rate <= 0 {
		rate = rec.Info().SampleRate
	}
	// SR 会更新排序器使用的时间基准，必须和 RTP 输入串行处理。
	tr.reports.mu.Lock()
	var p *rtp.Packet
	var err error
	if owned != nil {
		p, err = rec.input.InputOwnedInterleaved(tr.desc.Type, rate, owned)
	} else {
		p, err = rec.input.Input(tr.desc.Type, rate, data)
	}
	var report []byte
	if p != nil {
		report = tr.reports.update(p)
	}
	tr.reports.mu.Unlock()
	if err != nil {
		return err
	}
	if rec.err != nil || p == nil {
		return rec.err
	}
	return s.sendReport(tr, report, p.SSRC())
}

// validRemuxFrame 只有 MPEG 音频的 SDP 时钟和实际采样率不同，必须先等到能解析声道的首帧。
func (rec *receiver) validRemuxFrame(f media.Frame) bool {
	if f.Codec != media.CodecMP2A || rec.mpaParsed {
		return true
	}
	_, rec.mpaParsed = media.ParseMPEGAudioFrame(f.Payload())
	return rec.mpaParsed
}

// forward 解包后分发给转协议和录制，原路播放订阅经验证的包，保持分片和时间戳。
func (rec *receiver) forward(s *session, p *rtp.Packet) {
	frames, key, dropped := rec.decodeFrames(s, p)
	if dropped {
		defer invalidateReplay(s)
	}
	for _, f := range frames {
		if err := rec.inputFrame(s, f); err != nil {
			rec.err = err
			return
		}
	}
	s.source.AddBytes(p.Type, uint64(len(p.RTP())))
	if s.stream.remux {
		return
	}
	s.stream.latest[p.Type].Store(p)
	key = key || s.idleVideo(p)
	s.stream.cache.writeTo(s.stream.packets, p, key, s.srv.merge())
}

// inputFrame 按输入轨道更新统计，重封装路径经就绪检查后再分发，避免把帧重复交给其他协议。
func (rec *receiver) inputFrame(s *session, f media.Frame) error {
	if s.stream.remux && !rec.validRemuxFrame(f) {
		return nil
	}
	decoded, err := rec.track.Input(f)
	if err != nil {
		return err
	}
	rec.mu.Lock()
	rec.info = rec.track.Info()
	rec.mu.Unlock()
	if s.stream.remux {
		for _, frame := range decoded {
			if err := s.stream.pub.readySink.InputDecodedFrame(frame); err != nil {
				return err
			}
		}
		return nil
	}
	// JPEG 的前三帧用于学习宽高和帧率，还没有从接收轨道输出。让转协议轨道只接收有效帧。
	if f.Codec == media.CodecJPEG && len(decoded) == 0 {
		return nil
	}
	if m := s.stream.pub.Muxer(); m != nil {
		if _, err := m.Sink().InputFrame(f); err != nil {
			return err
		}
	}
	return nil
}

// decodeFrames 保持原 RTP 解包路径，额外标记缺包后旧 GOP 不适合冷重放。
func (rec *receiver) decodeFrames(s *session, p *rtp.Packet) (frames []media.Frame, key, dropped bool) {
	if rec.extra != nil {
		frames = rec.extra(p)
		for _, f := range frames {
			key = key || f.IsKey()
		}
		return
	}
	if rec.video != nil {
		frames, key = rec.video.Input(p)
		dropped = rec.video.GOPDropped()
		if dropped {
			invalidateReplay(s)
		}
	}
	if rec.audio != nil {
		if rec.haveAudioSeq && p.Seq() != rec.audioSeq+1 {
			invalidateReplay(s)
		}
		rec.haveAudioSeq, rec.audioSeq = true, p.Seq()
		frames = rec.audio.Input(p)
	}
	return
}

// invalidateReplay 只使缓存的历史资格失效，不影响实时媒体、录像或其他输出。
func invalidateReplay(s *session) {
	if m := s.stream.pub.Muxer(); m != nil {
		m.InvalidateFrameHistory()
	}
}

// idleVideo 复刻官方的怪癖：所有轨道就绪后，只要没有任何转协议输出、录像或帧订阅在用，
// 原生推流的每个视频包都按关键帧起点处理，合并写缓冲因此逐包刷出。
func (s *session) idleVideo(p *rtp.Packet) bool {
	m := s.stream.pub.Muxer()
	if p.Type != media.TrackVideo || m == nil {
		return false
	}
	for _, tr := range s.tracks {
		if tr.rec.track != nil && !tr.rec.Ready() {
			return false
		}
	}
	return !m.IsEnabled()
}

// Tracks 按官方的逆序提供已识别轨道，避免向查询接口暴露解包器的可变状态。
func (s *session) Tracks(ready bool) []media.Track {
	var tracks []media.Track
	for i := len(s.tracks) - 1; i >= 0; i-- {
		rec := s.tracks[i].rec
		if rec.Info().CodecName != "" && (!ready || rec.Ready()) {
			tracks = append(tracks, rec)
		}
	}
	return tracks
}

// Info 加锁复制统计供并发访问。
func (rec *receiver) Info() media.TrackInfo { rec.mu.Lock(); defer rec.mu.Unlock(); return rec.info }

// Codec 返回当前快照的编码。
func (rec *receiver) Codec() media.CodecID { return rec.Info().CodecID }

// Ready 按轨道配置的就绪状态回答查询。
func (rec *receiver) Ready() bool { return rec.Info().Ready }

// Input 禁止查询者绕过接收器写入媒体数据。
func (rec *receiver) Input(media.Frame) ([]media.Frame, error) {
	return nil, fmt.Errorf("RTSP 查询轨道只读")
}

// SubscribePackets 暴露只读的原生 RTP 订阅，让转推保留现有分片和时间戳。
// 包队列必须至少容纳一个合并写的合法最大批次，避免调度尚未轮到读者就误踢。
func (l *live) SubscribePackets() ([]*rtsp.SDPTrack, *ring.Subscriber[*rtp.Packet]) {
	return l.tracks, l.packets.Subscribe(ring.SubOptions{QueueSize: maxCachedPackets})
}
