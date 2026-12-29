package webrtc

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtspserver"
	"github.com/gowvp/go-zlmediakit/internal/stat"
	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"
)

// PublishRequest 只在推流鉴权通过后创建，保留原始查询串供流状态回调使用。
type PublishRequest struct {
	Info     media.MediaInfo
	Sock     media.SockInfo
	Option   media.ProtocolOption
	Registry *media.Registry
	Outputs  map[media.OutputKind]media.OutputFactory
}

// outputTuple 使用 Hook 指定的实际输出名作为唯一键，忽略各会话不同的查询参数。
func (req PublishRequest) outputTuple() media.MediaTuple {
	t := req.Info.MediaTuple
	t.Params = ""
	if req.Option.StreamReplace != "" {
		t.Stream = req.Option.StreamReplace
	}
	return t
}

// claim 在首帧和轨道就绪之间独占输出目录，防止两个同名推流都去初始化切片器。
func (m *Manager) claim(req PublishRequest) bool {
	t := req.outputTuple()
	if req.Registry.Find("rtsp", t.Vhost, t.App, t.Stream) != nil {
		return false
	}
	_, loaded := m.writers.LoadOrStore(t, struct{}{})
	return !loaded
}

// releasePush 等各个输出关闭完毕再允许下一路推流使用同名目录。
func (m *Manager) releasePush(req PublishRequest) {
	m.writers.Delete(req.outputTuple())
}

// publisher 在会话协程串行处理音视频帧，轨道读取协程不直接操作注册表。
type publisher struct {
	// 独立数据段没有音视频帧，只有通道收到消息时才续期。
	dataOnly  bool
	manager   *Manager
	pc        *pion.PeerConnection
	videoSSRC atomic.Uint32
	// 主动 WHEP 拉流没有本地应答，沿用配置快照；显式的 0 则关闭 REMB。
	rembBitRate *uint64
	PublishRequest
	snap    *config.Snapshot
	plans   []*playTrack
	frames  chan inboundFrame
	rids    []string
	mux     *media.Muxer
	sources []*media.Source
	cancel  context.CancelFunc
	// stats 是整个推流会话共用的丢包统计，各层 simulcast 发布者共享同一份。
	stats *lossStats
	// rtspSDP 是按应答里协商的编码生成的 RTSP 媒体段，协商完成后只读。
	rtspSDP string
	// raw 是 rtsp.directProxy 直通时的 RTSP 输出，推流端的 RTP 包原样写进去；没有直通时为空。
	raw *rtspserver.RawStream
	// keyBuf 暂存尚未写入 raw 的 H264 参数集包（SPS/PPS），等 IDR 或下一个非参数集包到达时一起原子写入，
	// 防止音频包在两个视频写入之间触发 merge-write 刷出，把 SPS/PPS 和 IDR 分到不同 GOP。
	keyBuf []rtspserver.RawPacket
	// rawMids 是 rtspSDP 里公布的各类轨道对应的 offer 媒体段编号，协商完成后只读。
	rawMids map[media.TrackType]string
}

// negotiatePush 只接受可以解包的媒体，复用播放端的单端口 ICE 和候选生成逻辑。
func (p *player) negotiatePush(offer *sdp.SessionDescription, ip string, cfg Settings, snap *config.Snapshot) (string, string, error) {
	pub := p.push
	pub.snap, pub.cancel, pub.pc = snap, p.cancel, p.pc
	pub.rembBitRate = new(cfg.RembBitRate)
	pub.dataOnly = bundleOnlyData(offer)
	raw, err := offer.Marshal()
	if err != nil {
		return "", "", errors.New(invalidOrigin)
	}
	if err = p.pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeOffer, SDP: string(raw)}); err != nil {
		return "", "", errors.New(invalidOrigin)
	}
	p.pc.OnTrack(p.receiveTrack)
	local, err := p.localAnswer()
	if err != nil {
		return "", "", err
	}
	active := false
	for _, md := range offer.MediaDescriptions {
		tr := pushTrack(offer, md, cfg)
		if tr.active && tr.codec == media.CodecH264 {
			tr.rids = simulcastRIDs(md)
			pub.rids = tr.rids
		}
		active = active || tr.active
		pub.plans = append(pub.plans, tr)
	}
	if !active && !pub.dataOnly {
		return "", "", errors.New(noActiveMedia)
	}
	// 官方只在直通时把应答里协商的描述当作 RTSP 描述；关闭直通后描述由复用器按轨道生成，负载类型和参数都不同。
	if snap.Bool("rtsp.directProxy") {
		pub.rtspSDP = pub.rtspMedia(offer, cfg)
		pub.rawMids = pub.announcedMids(offer)
	}
	return renderAnswer(offer, local, pub.plans, ip, cfg)
}

// bundleOnlyData 只放行独立的零端口 BUNDLE 数据通道。上游启用 SCTP 时接受该段，固定镜像不带 SCTP。
// Pion 协商成功后公开实际监听端口；不把 application 注册成音视频轨道，也不改变普通推流的校验。
func bundleOnlyData(offer *sdp.SessionDescription) bool {
	if len(offer.MediaDescriptions) != 1 {
		return false
	}
	md := offer.MediaDescriptions[0]
	m := md.MediaName
	if m.Media != "application" || m.Port.Value != 0 || !slices.Equal(m.Protos, []string{"UDP", "DTLS", "SCTP"}) ||
		!slices.Equal(m.Formats, []string{"webrtc-datachannel"}) || !hasAttr(md.Attributes, "bundle-only") || hasAttr(md.Attributes, "inactive") {
		return false
	}
	mid, hasMid := md.Attribute("mid")
	group, hasGroup := offer.Attribute("group")
	raw, hasPort := md.Attribute("sctp-port")
	port, err := strconv.ParseUint(raw, 10, 16)
	return hasMid && hasGroup && hasPort && err == nil && port != 0 && mid != "" && group == "BUNDLE "+mid
}

// pushTrack 按输入方向和编码选择实际接收的轨道，保留未启用的媒体段编号。
func pushTrack(offer *sdp.SessionDescription, md *sdp.MediaDescription, cfg Settings) *playTrack {
	tr := &playTrack{inbound: true}
	kind := media.TrackTypeByName(md.MediaName.Media)
	pt, ok := pickPayloadType(md, cfg.receiveCodecs(kind))
	if !ok {
		tr.plan = inactiveCodec(offer, md, cfg, false)
		return tr
	}
	plan, err := offer.GetCodecForPayloadType(pt)
	tr.codec = media.CodecByName(plan.Name)
	if err != nil || plan.ClockRate == 0 || plan.ClockRate != rtcClock(tr.codec) || tr.codec.TrackType() != kind {
		return tr
	}
	tr.plan = plan
	tr.active = md.MediaName.Port.Value != 0 && !hasAttr(md.Attributes, "inactive") && !hasAttr(md.Attributes, "recvonly")
	return tr
}

// 允许超长：每路 RTP 的解码、首包和反馈状态都由同一读取协程独占。
// receiveTrack 由 pion 解密，复用 RTP 收流的排序和解包逻辑，每条轨道维护独立序号和时钟。
func (p *player) receiveTrack(remote *pion.TrackRemote, receiver *pion.RTPReceiver) {
	if p.flow != nil {
		go p.readPushReports(receiver, remote.RID())
	}
	codec := remote.Codec()
	input := rtp.NewTrack(p.push.snap.Uint32("rtp.rtpMaxSize"), nil)
	_, name, _ := strings.Cut(codec.MimeType, "/")
	id := media.CodecByName(name)
	decode := rtcDecoder(id)
	if decode == nil || codec.ClockRate != rtcClock(id) {
		return
	}
	// 主动 WHEP 由 Pion 按对端 answer 过滤。WHIP 还需核对公开应答所选的唯一主编码。
	if len(p.push.plans) > 0 && !slices.ContainsFunc(p.push.plans, func(tr *playTrack) bool {
		return tr.active && tr.codec == id && tr.plan.PayloadType == uint8(codec.PayloadType)
	}) {
		return
	}
	kind := id.TrackType()
	if kind == media.TrackVideo {
		p.push.videoSSRC.Store(uint32(remote.SSRC()))
	}
	input.SetPayloadType(uint8(codec.PayloadType))
	input.OnBeforeSort = func(pkt *rtp.Packet) { p.push.stats.onPacket(kind, pkt) }
	raw := p.push.rtspSDP != "" && p.announced(receiver, kind)
	mid := midExtensionID(receiver.GetParameters().HeaderExtensions)
	input.OnSorted = func(pkt *rtp.Packet) {
		frames, key := decode(pkt)
		p.sendFrames(remote, frames)
		if raw {
			clearExtension(pkt.RTP(), mid)
			p.sendItem(inboundFrame{rid: remote.RID(), ssrc: uint32(remote.SSRC()), pkt: pkt, key: key})
		}
	}
	reorder := pushInput(input, id, int(codec.ClockRate), func(err error) {
		slog.Debug("WebRTC 推流报文无效", "err", err)
		p.cancel()
	})
	defer reorder.Close()
	send := reorder.Input
	last, bitrate := time.Now(), p.push.videoBitrate(codec)
	buf := make([]byte, rtp.DefaultMaxSizeKB*1024)
	for p.ctx.Err() == nil {
		n, _, err := remote.Read(buf)
		if err != nil {
			slog.Debug("WebRTC 推流读取结束", "err", err)
			p.cancel()
			return
		}
		if kind == media.TrackVideo && time.Since(last) > videoFeedbackInterval {
			p.push.sendVideoFeedback(bitrate)
			last = time.Now()
		}
		if err := send(buf[:n]); err != nil {
			slog.Debug("WebRTC 推流报文无效", "err", err)
			p.cancel()
			return
		}
	}
}

// pushInput 是每条推流轨道进入排序器的唯一入口：先在开头按序号整理一小段首批包，
// 再（H264）恢复开头的参数集顺序，最后交给排序器。
// 排序器把第一个到达的包当起点，首批包乱序或 PPS 先到都会让 SPS 被当成迟到包丢掉，所以整理放在入口里，
// 调用方拿不到绕过整理的发送函数。fail 在窗口到期定时放出出错时调用；会话结束要调用返回值的 Close。
func pushInput(input *rtp.Track, id media.CodecID, rate int, fail func(error)) *startReorder {
	send := func(raw []byte) error {
		_, err := input.Input(id.TrackType(), rate, raw)
		return err
	}
	if id == media.CodecH264 {
		send = layerStart(send)
	}
	return newStartReorder(send, fail, input.SetNtpStamp)
}

// sendFrames 只在会话仍有效时向复用器交帧，避免关闭后读协程堵在通道里。
// GOP 边界由复用器根据帧内容判断，不需要解包器的 GOP 标识。
func (p *player) sendFrames(remote *pion.TrackRemote, frames []media.Frame) {
	for _, f := range frames {
		p.sendItem(inboundFrame{rid: remote.RID(), ssrc: uint32(remote.SSRC()), frame: f})
	}
}

// sendItem 把一帧或一个原始包交给会话协程，会话已结束时丢弃。
func (p *player) sendItem(item inboundFrame) {
	select {
	case p.push.frames <- item:
	case <-p.ctx.Done():
	}
}

// run 收到首帧才创建切片和录制输出，未接通或空闲的协商不会产生流和磁盘文件。
func (pub *publisher) run(p *player) {
	detach := pub.attachSession(p)
	defer detach()

	timer := time.NewTimer(p.timeout)
	defer timer.Stop()

	layers := make(map[string]*publisher)
	defer func() {
		for _, layer := range layers {
			layer.shutdown()
			pub.manager.releasePush(layer.PublishRequest)
		}
	}()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-timer.C:
			return
		case <-p.alive:
			timer.Reset(p.timeout)
		case item := <-pub.frames:
			if err := pub.distribute(layers, item); err != nil {
				slog.Warn("WebRTC 推流写帧失败", "err", err)
				return
			}
			timer.Reset(p.timeout)
		}
	}
}

// attachSession 将推流会话登记进全局会话表，支持 getAllSession 查询。
// 官方对 UDP 的 WebRtcSession 执行 kick_session 仅清理会话表而不中断推流，此处保持一致。
func (pub *publisher) attachSession(p *player) func() {
	if p.registry == nil {
		return func() {}
	}
	sock := pub.Sock()
	info := netx.SessionInfo{
		Kind:      sessionKind,
		Proto:     netx.UDP,
		CreatedAt: time.Now(),
		PeerIP:    sock.PeerIP,
		PeerPort:  int(sock.PeerPort),
		LocalIP:   sock.LocalIP,
		LocalPort: int(sock.LocalPort),
	}
	fd := int(p.viewID)
	if tr := p.pc.SCTP(); tr != nil {
		if pair, err := tr.Transport().ICETransport().GetSelectedCandidatePair(); err == nil && pair != nil {
			info.PeerIP, info.PeerPort = pair.Remote.Address, int(pair.Remote.Port)
			info.LocalIP, info.LocalPort = pair.Local.Address, int(pair.Local.Port)
			fd = int(pair.Remote.Port)
		}
	}
	_, remove := p.registry.AttachKeep(info, fd, func() {})
	release := p.registry.Stats.Track(stat.UdpSession, stat.Socket)
	return func() {
		remove()
		release()
	}
}

// open 让复用器在轨道参数齐备时登记流，使用与 RTP 推流一致的等待和缓存配置。
func (pub *publisher) open() error {
	snap := pub.snap
	cfg := media.MuxerConfig{RTCAudio: true, GopCache: snap.Int("rtp_proxy.gop_cache"), Sink: media.SinkConfig{
		WaitTrackReady:    snap.Duration("general.wait_track_ready_ms", time.Millisecond),
		WaitAddTrack:      snap.Duration("general.wait_add_track_ms", time.Millisecond),
		WaitAudioData:     snap.Duration("general.wait_audio_track_data_ms", time.Millisecond),
		UnreadyFrameCache: snap.Int("general.unready_frame_cache"),
	}}
	// 官方 WebRtcPusher 直通时写入 RTSP 源本身，首播和复接都能读到已有 GOP。
	// 只调整这一路的复用器选项，保留推流鉴权返回的原始配置。
	opt := pub.Option
	if pub.rtspSDP != "" {
		opt.RTSPDemand = false
	}
	if err := pub.openRaw(); err != nil {
		return err
	}
	if pub.raw != nil {
		cfg.DirectReaders = pub.raw.Source.ReaderCount
	}
	pub.mux = pub.Registry.NewMuxer(pub.Info.MediaTuple, opt, pub.Outputs, cfg, media.MuxerEvents{AllTrackReady: pub.register, CloseSource: pub.Close})
	pub.mux.SetOrigin(pub)
	source := media.NewPublisher(pub.mux.Sink(), nil, nil)
	if err := pub.initTracks(source); err != nil {
		return err
	}
	// 直通模式下官方的 RTSP 源在收到第一个 RTP 包时就登记，此时轨道还只有 SDP 里的信息、没有就绪；
	// 关闭直通后 RTSP 源由复用器生成描述，要等轨道就绪才登记。
	if pub.rtspSDP != "" && !pub.registerSources(pub.Option.EnableRTSP, "rtsp") {
		return errRegisterRTSP
	}
	return source.AddTrackCompleted()
}

// initTracks 按协商出的有效轨道初始化发布器的音视频轨道，Opus 固定双声道，其余音频单声道。
func (pub *publisher) initTracks(source *media.Publisher) error {
	for _, tr := range pub.plans {
		if !tr.active {
			continue
		}
		var err error
		switch tr.codec.TrackType() {
		case media.TrackVideo:
			_, err = source.InitVideo(media.PublisherVideo{Codec: tr.codec})
		case media.TrackAudio:
			channels := 1
			if tr.codec == media.CodecOpus {
				channels = 2
			}
			_, err = source.InitAudio(media.PublisherAudio{Codec: tr.codec, SampleRate: int(tr.plan.ClockRate), Channels: channels, SampleBit: 16})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// errRegisterRTSP 表示 RTSP 源同名竞争失败，推流会话随即结束。
var errRegisterRTSP = errors.New("登记 WebRTC 推流的 RTSP 源失败")

// register 在全部轨道就绪时登记 ts 和 fmp4（直通模式的 RTSP 已在首包时登记，关闭直通时 RTSP 也在这里先登记），同名竞争失败就关闭当前会话，
// RTMP 和 HLS 由各自的输出登记。
func (pub *publisher) register(_ []media.Track) {
	o := pub.Option
	if pub.rtspSDP == "" && !pub.registerSources(o.EnableRTSP, "rtsp") {
		return
	}
	if pub.registerSources(o.EnableTS, "ts") {
		pub.registerSources(o.EnableFMP4, "fmp4")
	}
}

// registerSources 按开关登记一个协议的源，同名竞争失败时关闭当前会话并返回 false；开关关闭视为成功。
func (pub *publisher) registerSources(enabled bool, schema string) bool {
	if !enabled {
		return true
	}
	src := media.NewSource(schema, pub.mux.Tuple(), pub.snap.Bool("general.enableVhost"), nil)
	if schema == media.SchemaRTSP && pub.raw != nil {
		src = pub.raw.Source
	}
	src.SetOrigin(pub)
	if err := pub.Registry.Register(src); err != nil {
		slog.Warn("登记 WebRTC 推流失败", "err", err)
		pub.cancel()
		return false
	}
	pub.sources = append(pub.sources, src)
	return true
}

// shutdown 先关复用器、再注销本次会话登记的源，顺序和官方析构一致：复用器里的 hls 先收尾登记，其余流随后才注销。
// 只注销自己登记的源，避免同名推流互相清理。
func (pub *publisher) shutdown() {
	if pub.mux != nil {
		pub.mux.Close()
	}
	if pub.raw != nil {
		pub.raw.Close()
	}
	for _, s := range pub.sources {
		s.Unregister()
	}
}

// SnapshotOnChange 表示注册通知可以在事件发生时立刻生成：这一路的轨道读取走无锁快照，不会和事件调用方持有的锁互相等待。
func (pub *publisher) SnapshotOnChange() bool { return true }

// Type 返回推流来源，供媒体列表和状态回调识别。
func (pub *publisher) Type() media.OriginType { return media.OriginRTCPush }

// URL 沿用协商时的媒体地址，便于回调关联推流来源。
func (pub *publisher) URL() string { return pub.Info.URL() }

// Sock 返回连接快照，避免外部修改授权时的地址。
func (pub *publisher) Sock() *media.SockInfo { s := pub.PublishRequest.Sock; return &s }

// Close 通知会话协程统一注销各协议的流。
func (pub *publisher) Close() bool { pub.cancel(); return true }

// Muxer 让播放端订阅来自同一次推流的真实媒体帧。
func (pub *publisher) Muxer() *media.Muxer { return pub.mux }

// Tracks 交给复用器统一返回当前已识别的轨道信息。
func (pub *publisher) Tracks(ready bool) []media.Track { return pub.mux.Tracks(ready) }

// LossRate 返回某类轨道最近一个统计区间的丢包率，实现 media.LossRater。
func (pub *publisher) LossRate(t media.TrackType) float32 { return pub.stats.rate(t) }

// RegistLoss 实现 media.RegistLossRater：WebRTC 推流的注册通知总是带 loss。
func (pub *publisher) RegistLoss() bool { return true }

// RegistLossRate 返回注册通知里某类轨道的丢包率，实现 media.RegistLossRater。
func (pub *publisher) RegistLossRate(t media.TrackType, schema string) float32 {
	snap := pub.snap
	if pub.manager != nil {
		snap = pub.manager.cfg.Snapshot()
	}
	var first, frame string
	if pub.Option.EnableRTSP && hook.StreamChangedAllowed(snap, media.SchemaRTSP) {
		first = media.SchemaRTSP
	} else if pub.Option.EnableFMP4 && hook.StreamChangedAllowed(snap, media.SchemaFMP4) {
		first = media.SchemaFMP4
	}
	if pub.Option.EnableRTMP && hook.StreamChangedAllowed(snap, media.SchemaRTMP) {
		frame = media.SchemaRTMP
	} else if pub.Option.EnableTS && hook.StreamChangedAllowed(snap, media.SchemaTS) {
		frame = media.SchemaTS
	}
	return pub.stats.registRate(t, schema, first, frame)
}
