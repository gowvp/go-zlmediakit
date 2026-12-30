package webrtc

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	pionrtp "github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"
)

const (
	// maxBatch 是官方 PacketCache 在时间戳不变时允许积累的最大包数。
	maxBatch = 1024
	// maxConfig 是 H265 的 VPS、SPS、PPS 数量上限。
	maxConfig = 3
	// readyPollInterval 是播放协商等待来源轨道就绪时的轮询间隔。
	readyPollInterval = 5 * time.Millisecond
	// rollbackMS 是官方分批策略判断时间戳回退的毫秒阈值。
	rollbackMS = 500

	// invalidOrigin 和 noActiveMedia 是官方版返回给客户端的 SDP 校验结果。
	invalidOrigin = "Assertion failed: (!origin.empty()), function checkValid, file /opt/media/ZLMediaKit/webrtc/Sdp.cpp, line 1373."
	missingMedia  = "Assertion failed: (!media.empty()), function checkValid, file /opt/media/ZLMediaKit/webrtc/Sdp.cpp, line 1376."
	noActiveMedia = "Assertion failed: (have_active_media, 必须确保最少有一个活跃的track), function checkValid, file /opt/media/ZLMediaKit/webrtc/Sdp.cpp, line 1393."
	// streamID 和 trackPrefix 是官方浏览器侧可见的媒体标识。
	streamID    = "zlmediakit-stream"
	trackPrefix = "zlmediakit-track-"
)

// playTrack 把来源轨道、协商参数和单会话的打包状态放在一起，确保只分发与源相符的帧。
type playTrack struct {
	inserted               uint16
	rids                   []string
	waitKey                bool
	armed                  bool
	playback               bool // 只给响应播放请求的轨道修正切片边界，主动推流沿用源打包顺序。
	lowLatency             bool
	otherStamp, videoStamp uint64
	pending                []*rtp.Packet
	immediate              bool
	mergeMS                uint64
	configFrames           [][]byte
	started                bool
	firstIDRSeen           bool // SPS、PPS 后的 P 帧可能带兼容关键帧标记，这里只接受真正的 IDR。
	flushFirstIDR          bool // 已经先发过其他画面时，首个 IDR 收齐后直接出包。
	nextAudio              uint32
	index                  int // 协商选中的源轨道，防止相同编码的其他帧进入会话。
	codec                  media.CodecID
	plan                   sdp.Codec
	active                 bool
	inbound                bool
	duplex                 bool
	aac                    []byte
	bfilter                *bFrameFilter // 仅 rtc.bfilter 与 rtsp.directProxy 同时开启且来源为 H.264 时存在。
	sender                 *pion.RTPSender
	local                  *pion.TrackLocalStaticRTP
	encode                 func(media.Frame) []*rtp.Packet
	flushH264              func() []*rtp.Packet // 只有低延迟 H264 播放需要在短暂无新切片时发出末片。
}

// negotiate 保留 pion 的 ICE 凭据、证书和 SSRC，响应只调整官方版对外公布的描述。
func (p *player) negotiate(raw, ip string, cfg Settings, snap *config.Snapshot) (string, string, error) {
	if p.push != nil && strings.Contains(raw, "\no=") && !strings.Contains(raw, "\nm=") {
		return "", "", errors.New(missingMedia)
	}
	offer, err := NormalizeOffer(raw)
	if err != nil {
		return "", "", errors.New(invalidOrigin)
	}
	if p.push != nil {
		return p.negotiatePush(offer, ip, cfg, snap)
	}
	return p.negotiatePlay(offer, ip, cfg, snap)
}

// negotiatePlay 只将来源中已就绪的轨道绑定到发送端，避免请求不存在的媒体。
func (p *player) negotiatePlay(offer *sdp.SessionDescription, ip string, cfg Settings, snap *config.Snapshot) (string, string, error) {
	plans := make([]*playTrack, len(offer.MediaDescriptions))
	tracks := p.readyTracks(snap.Duration("general.wait_track_ready_ms", time.Millisecond))
	if p.talk != nil {
		p.pc.OnTrack(p.receiveVoice)
	}
	for i, md := range offer.MediaDescriptions {
		plans[i] = chooseTrack(offer, md, tracks, cfg)
		if p.talk != nil {
			p.talk.configure(plans[i], md, tracks)
		}
		if plans[i].active && !plans[i].inbound {
			p.outputs = append(p.outputs, plans[i])
		}
	}
	if len(p.outputs) == 0 && (p.talk == nil || p.talk.audio == nil) {
		return "", "", errors.New(noActiveMedia)
	}
	normalized, err := offer.Marshal()
	if err != nil {
		return "", "", errors.New(invalidOrigin)
	}
	if err = p.pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeOffer, SDP: string(normalized)}); err != nil {
		return "", "", errors.New(invalidOrigin)
	}
	for i, tr := range plans {
		if !tr.active || tr.inbound {
			continue
		}
		if err := tr.bind(p.pc, i, snap); err != nil {
			return "", "", err
		}
	}
	local, err := p.localAnswer()
	if err != nil {
		return "", "", err
	}
	return renderAnswer(offer, local, plans, ip, cfg)
}

// readyTracks 返回来源已就绪的轨道。来源已经登记、轨道也已加入但还没全部就绪时（WHIP 推流在首包就登记 RTSP），
// 官方按已登记的 SDP 直接应答全部轨道，这里在 wait 时限内轮询等到全部就绪，而不是只带先就绪的那几条；
// 来源根本没有轨道，或者全部已就绪时不等，保持立即返回。超时后返回当时已就绪的轨道。
func (p *player) readyTracks(wait time.Duration) []media.Track {
	if p.allReady() {
		return p.src.Tracks(true)
	}
	tick := time.NewTicker(readyPollInterval)
	defer tick.Stop()
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return nil
		case <-deadline.C:
			return p.src.Tracks(true)
		case <-tick.C:
			if p.allReady() {
				return p.src.Tracks(true)
			}
		}
	}
}

// allReady 判断来源的轨道是否都已就绪；没有任何轨道也算就绪，由后面的协商报告没有可用媒体。
func (p *player) allReady() bool {
	return len(p.src.Tracks(true)) == len(p.src.Tracks(false))
}

// localAnswer 等待共享端口完成注册后才发布 SDP，避免客户端第一批 STUN 到达时还找不到会话。
func (p *player) localAnswer() (*sdp.SessionDescription, error) {
	answer, err := p.pc.CreateAnswer(nil)
	if err != nil {
		return nil, errors.New(noActiveMedia)
	}
	done := pion.GatheringCompletePromise(p.pc)
	if err = p.pc.SetLocalDescription(answer); err != nil {
		return nil, errors.New(noActiveMedia)
	}
	select {
	case <-done:
		return NormalizeOffer(p.pc.LocalDescription().SDP)
	case <-p.ctx.Done():
		return nil, p.ctx.Err()
	}
}

// chooseTrack 按真实来源选择编码，只有未匹配的媒体段才用配置偏好生成 inactive 应答。
func chooseTrack(offer *sdp.SessionDescription, md *sdp.MediaDescription, tracks []media.Track, cfg Settings) *playTrack {
	out := &playTrack{playback: true}
	kind := media.TrackTypeByName(md.MediaName.Media)
	known := false
	for _, t := range tracks {
		if t.Codec().TrackType() != kind {
			continue
		}
		known = true
		// 国标推流返回锁内生成的快照，和原生 AAC 轨道一样提供 AudioSpecificConfig。
		if a, ok := t.(interface{ Config() []byte }); ok && t.Codec() == media.CodecAAC {
			out.aac = a.Config()
		}
		pt, ok := pickPayloadType(md, []string{strings.ToUpper(t.Codec().Name())})
		if !ok || t.Codec() == media.CodecAAC {
			continue
		}
		plan, err := offer.GetCodecForPayloadType(pt)
		if err != nil || plan.ClockRate == 0 {
			continue
		}
		out.index = media.TrackIndex(t)
		out.codec, out.plan = t.Codec(), plan
		out.active = !hasAttr(md.Attributes, "inactive") && !hasAttr(md.Attributes, "sendonly") && md.MediaName.Port.Value != 0
		return out
	}
	out.plan = inactiveCodec(offer, md, cfg, known)
	return out
}

// inactiveCodec 对没有协商成功的媒体保留一条编码声明，避免改变浏览器的媒体段数量。
func inactiveCodec(offer *sdp.SessionDescription, md *sdp.MediaDescription, cfg Settings, known bool) sdp.Codec {
	prefs := cfg.PreferredCodecV
	if md.MediaName.Media == "audio" {
		prefs = cfg.PreferredCodecA
	}
	// 实际来源有这种轨道却不匹配时，官方版把 offer 的第一种格式标为 inactive。
	if known && len(md.MediaName.Formats) > 0 {
		if n, err := strconv.ParseUint(md.MediaName.Formats[0], 10, 8); err == nil {
			if plan, err := offer.GetCodecForPayloadType(uint8(n)); err == nil {
				return plan
			}
		}
		return sdp.Codec{}
	}
	if pt, ok := pickPayloadType(md, prefs); ok {
		if plan, err := offer.GetCodecForPayloadType(pt); err == nil {
			return plan
		}
	}
	return sdp.Codec{}
}

// bind 把选中的媒体轨道挂到 pion，实际发送时由 pion 负责 SSRC、负载类型和 SRTP 加密。
func (tr *playTrack) bind(pc *pion.PeerConnection, index int, snap *config.Snapshot) error {
	kind := tr.codec.TrackType()
	cap := pion.RTPCodecCapability{MimeType: kind.String() + "/" + tr.plan.Name, ClockRate: tr.plan.ClockRate, SDPFmtpLine: tr.plan.Fmtp}
	if kind == media.TrackAudio {
		cap.Channels = 1
		if tr.codec == media.CodecOpus {
			cap.Channels = 2
		}
	}
	var err error
	tr.local, err = pion.NewTrackLocalStaticRTP(cap, trackPrefix+strconv.Itoa(index), streamID)
	if err != nil {
		return errors.New(noActiveMedia)
	}
	tr.sender, err = pc.AddTrack(tr.local)
	if err != nil {
		return errors.New(noActiveMedia)
	}
	tr.lowLatency = snap.Bool("rtp.lowLatency")
	tr.immediate = snap.Bool("rtsp.lowLatency")
	tr.mergeMS = uint64(max(0, snap.Int("general.mergeWriteMS")))
	// 官方版的 B 帧过滤挂在直通 RTP 的发送路径上，directProxy 关闭时不会生效。
	if tr.codec == media.CodecH264 && snap.Bool(KeyBFilter) && snap.Bool("rtsp.directProxy") {
		tr.bfilter = &bFrameFilter{}
	}
	return tr.packetizer(snap)
}

// packetizer 复用经过官方金样验证的 H26x、G711 打包器，其他编码由 pion 处理负载分片。
func (tr *playTrack) packetizer(snap *config.Snapshot) error {
	kind := tr.codec.TrackType()
	mtu := snap.Int("rtp." + kind.String() + "MtuSize")
	maker, err := rtp.NewMaker(rtp.MakerConfig{Seq: 1, MTU: mtu, SampleRate: tr.plan.ClockRate, PayloadType: tr.plan.PayloadType, ShareVideoPayloads: tr.playback})
	if err != nil {
		return err
	}
	opts := rtp.VideoOptions{StapA: snap.Bool("rtp.h264_stap_a"), LowLatency: tr.lowLatency}
	var pay pionrtp.Payloader
	switch tr.codec {
	case media.CodecH264:
		tr.h264Packetizer(maker, opts)
	case media.CodecH265:
		tr.encode = rtp.NewH265Encoder(maker, opts).Input
	case media.CodecG711A, media.CodecG711U:
		tr.encode = rtp.NewG711Encoder(maker, 8000, 1, 16).Input
	case media.CodecVP8:
		pay = &codecs.VP8Payloader{}
	case media.CodecVP9:
		pay = &codecs.VP9Payloader{}
	case media.CodecAV1:
		pay = &codecs.AV1Payloader{}
	case media.CodecOpus:
		pay = &codecs.OpusPayloader{}
	default:
		return fmt.Errorf("不支持的播放编码 %s", tr.codec.Name())
	}
	if pay != nil {
		tr.encode = func(f media.Frame) []*rtp.Packet {
			parts := pay.Payload(uint16(maker.MaxSize()), f.Payload())
			packets := make([]*rtp.Packet, len(parts))
			for i, b := range parts {
				packets[i] = maker.Make(kind, b, i == len(parts)-1, f.PTS)
			}
			return packets
		}
	}
	return nil
}

// 允许超长：打包器与静默刷新共享当前接入单元的状态，需要在同一闭包内串行维护。
// h264Packetizer 复用按时间戳判断末片的打包器。固定官方版在低延迟下每片都置 Marker，Chrome 只显示第一片。
// WebRTC 低延迟播放还要识别同时间戳的新图像，不能把两个首片合并。独立 RTSP 保留原有打包行为。
func (tr *playTrack) h264Packetizer(maker *rtp.Maker, opts rtp.VideoOptions) {
	if !tr.playback || !opts.LowLatency {
		tr.encode = rtp.NewH264Encoder(maker, opts).Input
		return
	}
	opts.LowLatency = false
	enc := rtp.NewH264Encoder(maker, opts)
	// 入站明确表示后续还有切片时，静默超时不是帧边界；只在收到可信结束或下一张图像时结束。
	var open bool
	var pts uint64
	tr.flushH264 = func() []*rtp.Packet {
		if open {
			return nil
		}
		return enc.Flush()
	}
	tr.encode = func(f media.Frame) []*rtp.Packet {
		var out []*rtp.Packet
		if f.Decodable() || f.IsConfig() {
			out = enc.Flush()
			open = false
		}
		if open && pts != f.PTS {
			open = false
		}
		out = append(out, enc.Input(f)...)
		if f.IsConfig() || f.IsDroppable() {
			return out
		}
		switch f.H264Boundary {
		case media.H264BoundaryMore:
			open, pts = true, f.PTS
		case media.H264BoundaryEnd:
			if open {
				out = append(out, enc.Flush()...)
			}
			open = false
		}
		return out
	}
}

// write 每个输入帧只交给对应的轨道，按分片顺序发送，写失败时退出这一条会话。
func (tr *playTrack) write(f media.Frame) error {
	if f.Codec != tr.codec || f.TrackIndex() != tr.index {
		if tr.advance(f) {
			for _, part := range tr.pending {
				if err := tr.send(part); err != nil {
					return err
				}
			}
			tr.pending = nil
		}
		return nil
	}
	if tr.waitKey {
		return nil
	}
	if !tr.started && f.IsDroppable() {
		return nil
	}
	if !tr.started && f.IsConfig() && len(tr.configFrames) < maxConfig {
		tr.configFrames = append(tr.configFrames, f.Payload())
	}
	if err := tr.writePackets(tr.encode(f)); err != nil {
		return err
	}
	// 编码器输出的可能是上一个 NAL，必须等它发完才标记新进入的 IDR。
	if !tr.firstIDRSeen && tr.playback && tr.codec == media.CodecH264 && !tr.lowLatency && !tr.immediate && tr.mergeMS == 0 && f.IsRandomAccess() {
		tr.firstIDRSeen = true
		tr.flushFirstIDR = tr.started
	}
	return nil
}

// writePackets 逐包沿用当前轨道的合批和发送策略，定时发出的末片也走同一条路径。
func (tr *playTrack) writePackets(packets []*rtp.Packet) error {
	for _, pkt := range packets {
		for _, part := range tr.batch(pkt) {
			if err := tr.send(part); err != nil {
				return err
			}
		}
	}
	return nil
}

// batch 模拟 RTSP 来源对外可见的整帧刷新时机。默认缓存同时间戳分片，避免突发输入的尾帧被提前发出。
func (tr *playTrack) batch(pkt *rtp.Packet) []*rtp.Packet {
	if tr.immediate {
		return []*rtp.Packet{pkt}
	}
	var ready []*rtp.Packet
	if len(tr.pending) > 0 {
		stamp := tr.pending[0].NtpStamp
		if len(tr.pending) >= maxBatch || pkt.NtpStamp+rollbackMS < stamp || pkt.NtpStamp > stamp+tr.mergeMS || (tr.mergeMS == 0 && pkt.NtpStamp != stamp) {
			ready = tr.pending
			tr.pending = nil
		}
	}
	tr.pending = append(tr.pending, pkt)
	// 默认 H264 打包器收到下一幅画面才给上一幅加 Marker。冷接先发过 P 帧时，
	// 官方直通此时已发完首个 IDR，再等一次时间戳变化会多花一个帧周期。
	if tr.flushFirstIDR && pkt.Mark() {
		tr.flushFirstIDR = false
		if tr.pending[0].KeyStart {
			ready = append(ready, tr.pending...)
			tr.pending = nil
		}
	}
	return ready
}

// send 写入当前会话的 SRTP 轨道，首帧前补发配置，音频按采样数保持时钟连续；开启 B 帧过滤时在配置之后过滤视频包。
func (tr *playTrack) send(pkt *rtp.Packet) error {
	var packet pionrtp.Packet
	if err := pkt.ToPion(&packet); err != nil {
		return err
	}
	if !tr.started {
		if err := tr.sendConfig(packet.Header); err != nil {
			return err
		}
	}
	// 首两个音频帧的修正时间戳可能相同，G711 每个采样占一字节，按已发送的采样数衔接。
	if tr.codec == media.CodecG711A || tr.codec == media.CodecG711U {
		if tr.started && int32(packet.Timestamp-tr.nextAudio) < 0 {
			packet.Timestamp = tr.nextAudio
		}
		tr.nextAudio = packet.Timestamp + uint32(len(packet.Payload))
	}
	tr.started = true
	if tr.bfilter != nil && !tr.bfilter.process(&packet) {
		return nil
	}
	return tr.local.WriteRTP(&packet)
}

// sendConfig 沿用 WebRtcPlayer::sendConfigFrames 的顺序，在首个视频包前按倒推的序号补发原始参数集。
func (tr *playTrack) sendConfig(header pionrtp.Header) error {
	header.SequenceNumber -= uint16(len(tr.configFrames))
	header.Marker = false
	for _, data := range tr.configFrames {
		if err := tr.local.WriteRTP(&pionrtp.Packet{Header: header, Payload: data}); err != nil {
			return err
		}
		header.SequenceNumber++
	}
	tr.configFrames = nil
	return nil
}

// advance 即使只协商了一条轨道，也要按来源的另一条轨道推进 RTP 合批时钟。
// H26x 默认缓存一个 NAL，到下个图像才发关键帧；只有这个起点之后的音频属于首个可播放 GOP。
func (tr *playTrack) advance(f media.Frame) bool {
	if f.Codec.TrackType() == tr.codec.TrackType() {
		return false
	}
	stamp := f.PTS
	switch f.Codec {
	case media.CodecH264, media.CodecH265:
		if f.IsConfig() || f.IsDroppable() {
			return false
		}
		if !tr.lowLatency {
			stamp, tr.videoStamp = tr.videoStamp, stamp
			if !tr.armed {
				tr.waitKey = f.IsKey()
				tr.armed = true
				return false
			}
			tr.waitKey = false
		}
	case media.CodecG711A, media.CodecG711U, media.CodecOpus:
	default:
		return false
	}
	if stamp == tr.otherStamp {
		return false
	}
	tr.otherStamp = stamp
	return true
}
