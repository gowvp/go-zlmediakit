package rtsp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	pion "github.com/pion/rtp"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/version"
)

const (
	// 官方 PlayerBase 默认握手 10 秒，无媒体超时 5 秒。
	clientTimeout = 10 * time.Second
	mediaTimeout  = 5 * time.Second
)

// Puller 每次运行独立建连，代理可以复用地址重试。
type Puller struct {
	rawURL  string
	control atomic.Pointer[clientControl]
	// RTPType 按代理参数取值，0 走 TCP，1 指定 UDP，2 请求组播。
	RTPType int
	// receiver 是当前这次运行的媒体接收端，丢包率统计从它读取；还没连上时为空。
	receiver atomic.Pointer[clientReceiver]
}

// NewPuller 按官方代理的默认配置走 TCP 交织传输。
func NewPuller(raw string) *Puller { return &Puller{rawURL: raw} }

// Run 让 gortsplib 独占控制连接，避免保活响应和交织帧抢读。
// 允许超长：拨号和关闭共用一次运行的上下文，放在一起便于核对取消、关闭连接和释放媒体接收端的顺序。
func (p *Puller) Run(ctx context.Context, sink proxy.MediaSink) (err error) {
	defer func() {
		if e := sink.Close(); e != nil {
			err = errors.Join(err, e)
		}
	}()
	u, err := ParseClientURL(p.rawURL)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.address(), ReadTimeout: mediaTimeout, WriteTimeout: clientTimeout, UserAgent: version.ServerName()}
	control := &clientControl{client: c}
	c.OnRequest = control.playerRequest
	switch p.RTPType {
	case 0:
		c.Protocol = new(gortsplib.ProtocolTCP)
		c.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return proxy.TrackPull(sink, conn), nil
		}
	case 1:
		// 指定 UDP 时由调用方决定是否重试，不能在对端拒绝时悄悄改成 TCP。
		c.Protocol = new(gortsplib.ProtocolUDP)
		c.InitialUDPReadTimeout = mediaTimeout
		c.ListenPacket = func(network, address string) (net.PacketConn, error) {
			pc, err := net.ListenPacket(network, address)
			if err != nil {
				return nil, err
			}
			return proxy.TrackPullUDP(sink, pc), nil
		}
	case 2:
		c.Protocol = new(gortsplib.ProtocolUDPMulticast)
	default:
		return errors.New("rtsp: 无效的 rtp_type")
	}
	if err := c.Start(); err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, c.Close)
	defer stop()
	defer p.control.Store(nil)
	err = p.receiveStream(control, u.uri, sink, cancel)
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

// 允许超长：按握手顺序设置收包和应答，确保只在 PLAY 成功后才把代理交给调用方。
// receiveStream 用原始 SDP 确定配置帧和媒体类型，库负责会话、重排、反馈和保活。
func (p *Puller) receiveStream(control *clientControl, u *base.URL, sink proxy.MediaSink, cancel context.CancelCauseFunc) error {
	c := control.client
	desc, res, err := c.Describe(u)
	if err != nil {
		return p.responseError(base.Describe, err)
	}
	receiver := &clientReceiver{c: c, control: control, cancel: cancel, tracks: make(map[uint8]*clientTrack)}
	if waiter, ok := sink.(interface {
		AwaitUDPPlay() func([]media.TrackInfo) error
	}); ok && p.RTPType == 1 {
		receiver.udpPlay = waiter.AwaitUDPPlay()
	}
	if err := receiver.initRaw(sink, string(res.Body)); err != nil {
		return err
	}
	receiver.mux = rtmpmedia.NewMuxer(rtmpmedia.Config{DirectProxy: true}, func(pkt *rtmp.Packet) {
		if err := sink.WritePacket(pkt.Type, pkt.Timestamp, pkt.PayloadBytes()); err != nil {
			cancel(err)
		}
	})
	if err := p.publishReceiver(receiver, res.Body); err != nil {
		return err
	}
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		var status liberrors.ErrClientBadStatusCode
		if p.RTPType == 1 && errors.As(err, &status) && status.Code == base.StatusUnsupportedTransport && c.Transport().Session == nil {
			// 首条轨道就被拒绝时库还没有保存会话地址，官方仍会发 TEARDOWN。后续轨道失败由库负责清理。
			req := base.Request{Method: base.Teardown, URL: desc.BaseURL, Header: base.Header{"User-Agent": {c.UserAgent}}}
			if e := control.sendControl(req); e != nil {
				slog.Debug("清理被拒绝的 UDP 会话失败", "err", e)
			}
		}
		return p.responseError(base.Setup, err)
	}
	if err := sink.SetMetaData(receiver.mux.Metadata()); err != nil {
		return err
	}
	receiver.mux.OnTracksDone()
	c.OnPacketRTPAny(receiver.packet)
	if _, err := c.Play(nil); err != nil {
		return p.responseError(base.Play, err)
	}
	p.control.Store(control)
	if err := receiver.confirmUDP(); err != nil {
		return err
	}
	err = c.Wait()
	if p.RTPType == 1 && errors.As(err, new(liberrors.ErrClientUDPTimeout)) {
		return errors.New("receive rtp timeout")
	}
	return err
}

// responseError 显式 UDP 拉流按失败的握手步骤保留上游状态码和原因，其他协议仍使用库的错误。
func (p *Puller) responseError(method base.Method, err error) error {
	var status liberrors.ErrClientBadStatusCode
	if p.RTPType != 1 || !errors.As(err, &status) {
		return err
	}
	if method == base.Play {
		return fmt.Errorf("rtsp play failed:%d %s", status.Code, status.Message)
	}
	return fmt.Errorf("%s:%d %s", method, status.Code, status.Message)
}

// confirmUDP 只在 PLAY 成功后应答代理，与收包串行，避免首帧恰好到达时重复完成添加。
func (r *clientReceiver) confirmUDP() error {
	if r.udpPlay == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.udpPlay(r.udpTracks)
}

// publishReceiver 先清掉上一次连接留下的统计，等新接收端配置完成后才对外发布，
// 这样丢包率查询不会读到配置到一半的轨道，也不会读到上一次连接的数据。
func (p *Puller) publishReceiver(r *clientReceiver, body []byte) error {
	p.receiver.Store(nil)
	if err := r.configure(body); err != nil {
		return err
	}
	p.receiver.Store(r)
	return nil
}

// clientReceiver 串行写入同一媒体源，UDP 的不同轨道回调可以来自不同协程。
type clientReceiver struct {
	mu      sync.Mutex
	control *clientControl
	c       *gortsplib.Client
	cancel  context.CancelCauseFunc
	mux     *rtmpmedia.Muxer
	tracks  map[uint8]*clientTrack
	// order 保存轨道，转封装轨道在前、无转封装轨道在后，丢包率按轨道类型找第一条。
	order   []*clientTrack
	raw     proxy.RTPSink             // 要求直通原始 RTP 时才有，其余情况为空
	rawType map[uint8]*SDPTrack       // 直通时按负载类型找到轨道，决定包放在音频还是视频通道
	rawNTP  map[uint8]*media.NtpStamp // 直通时每个轨道各自的 RTP 到 NTP 时间换算
	rawLoss map[uint8]*clientTrack    // 直通时没有转封装轨道的编码，只用来统计丢包

	// UDP 拉流代理以 PLAY 确认协商结果，未收包前查询的轨道来自原始 SDP。
	udpPlay   func([]media.TrackInfo) error
	udpTracks []media.TrackInfo
}

// audioDecoder 把音频 RTP 包解成媒体帧，AAC 和 G.711 各有自己的实现。
type audioDecoder interface {
	Input(p *rtp.Packet) []media.Frame
}

type clientTrack struct {
	track media.Track
	// recv 统计这一路收到的 RTP 序号，用来算累计丢包率。
	recv *rtp.RecvContext
	// kind 只在没有转封装轨道（track 为空）时使用，记录这一路的音视频类型。
	kind    media.TrackType
	first   uint32
	started bool
	video   func(*rtp.Packet) ([]media.Frame, bool)
	audio   audioDecoder
}

// configure 用已验证的 SDP 解析器还原参数集，忽略不参与转协议的轨道。
func (r *clientReceiver) configure(body []byte) error {
	desc := ParseSDP(string(body))
	if ranges := desc.Tracks[0].attrValues("range"); len(ranges) > 0 {
		r.control.parseRange(ranges[0])
	}
	for _, s := range desc.AvailableTracks() {
		info, ok, err := s.TrackInfo()
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if r.udpPlay != nil {
			r.udpTracks = append(r.udpTracks, info)
		}
		t, ok, err := remuxTrack(s, info.CodecID)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		r.tracks[uint8(s.PT)] = t
		r.order = append(r.order, t)
		r.mux.OnTrack(t.track)
	}
	r.addRawLoss(desc.AvailableTracks())
	// 直通时即使没有可转封装的轨道（例如只有官方认识而转封装不认识的编码），原始 RTP 输出照常工作，所以不报错。
	if len(r.tracks) == 0 && r.raw == nil {
		return errors.New("rtsp: 没有可用的音视频轨道")
	}
	return nil
}

// addRawLoss 给直通时没有转封装轨道的编码也建丢包统计：官方对 SDP 里的所有轨道都统计丢包，
// 只有转封装认识的编码才有统计会让直通的流在 getMediaInfo 里丢了丢包率。
func (r *clientReceiver) addRawLoss(tracks []*SDPTrack) {
	if r.raw == nil {
		return
	}
	r.rawLoss = make(map[uint8]*clientTrack)
	for _, s := range tracks {
		if r.tracks[uint8(s.PT)] != nil {
			continue
		}
		t := &clientTrack{kind: s.Type, recv: rtp.NewRecvContext(nil)}
		r.rawLoss[uint8(s.PT)] = t
		r.order = append(r.order, t)
	}
}

// trackType 返回这一路的音视频类型，没有转封装轨道时用记下的类型。
func (t *clientTrack) trackType() media.TrackType {
	if t.track != nil {
		return t.track.Codec().TrackType()
	}
	return t.kind
}

// remuxTrack 按编码建转封装用的轨道和解包器；转封装不认识的编码返回 ok=false。
func remuxTrack(s *SDPTrack, codec media.CodecID) (t *clientTrack, ok bool, err error) {
	if codec == media.CodecG711A || codec == media.CodecG711U {
		tr, err := media.NewG711Track(codec, nil)
		if err != nil {
			return nil, false, err
		}
		return &clientTrack{track: tr, recv: rtp.NewRecvContext(nil), audio: rtp.NewCommonDecoder(codec)}, true, nil
	}
	tr, err := s.DecodeTrack(codec)
	if err != nil || tr == nil {
		return nil, false, err
	}
	t = &clientTrack{track: tr, recv: rtp.NewRecvContext(nil)}
	switch tr.Codec() {
	case media.CodecH264:
		t.video = rtp.NewH264Decoder().Input
	case media.CodecH265:
		t.video = rtp.NewH265Decoder().Input
	case media.CodecAAC:
		t.audio = rtp.NewAACDecoder()
	default:
		return nil, false, nil
	}
	return t, true, nil
}

// initRaw 在输出要求直通原始 RTP 时，先把上游 SDP 交给它建立新的直通输出，再记下每个负载类型对应的轨道。
// SDP 里没有可用音视频轨道时不直通，RTSP 输出仍由转封装生成。
func (r *clientReceiver) initRaw(sink proxy.MediaSink, sdp string) error {
	out, ok := sink.(proxy.RTPSink)
	if !ok || !out.WantRTP() {
		return nil
	}
	tracks := ParseSDP(sdp).AvailableTracks()
	if len(tracks) == 0 {
		return nil
	}
	if err := out.SetSDP(sdp); err != nil {
		return err
	}
	r.raw, r.rawType = out, make(map[uint8]*SDPTrack, len(tracks))
	for _, t := range tracks {
		r.rawType[uint8(t.PT)] = t
	}
	return nil
}

// packet 先把原始包直通给输出，再让库同步各轨道时钟，按毫秒解包和复用，避免把原始 RTP 当作视频帧交给代理。
func (r *clientReceiver) packet(m *description.Media, f format.Format, pkt *pion.Packet) {
	r.mu.Lock()
	defer r.mu.Unlock()
	start := false
	if t := r.rawLoss[pkt.PayloadType]; t != nil && f.ClockRate() > 0 {
		t.recv.OnRTP(pkt.SequenceNumber, pkt.Timestamp, 0, uint32(f.ClockRate()), pkt.MarshalSize())
	}
	if t := r.tracks[pkt.PayloadType]; t != nil && f.ClockRate() > 0 {
		start = r.convert(t, m, f, pkt)
	}
	r.forwardRaw(m, f, pkt, start)
}

// forwardRaw 把上游原包写进直通输出。关键帧起点沿用转封装解包器的判断；
// 转封装不认识的视频编码（例如没有解包器的编码）每个包都当作可起播的位置，音频没有关键帧概念。
func (r *clientReceiver) forwardRaw(m *description.Media, f format.Format, pkt *pion.Packet, start bool) {
	if r.raw == nil {
		return
	}
	desc := r.rawType[pkt.PayloadType]
	if desc == nil || f.ClockRate() <= 0 {
		return
	}
	data, err := pkt.Marshal()
	if err != nil {
		r.cancel(err)
		return
	}
	if r.tracks[pkt.PayloadType] == nil {
		start = desc.Type == media.TrackVideo
	}
	out := rtp.NewPacket(desc.Type, uint32(f.ClockRate()), data)
	out.NtpStamp = r.rawNtp(m, f, pkt)
	r.raw.WriteRTP(out, start)
}

// rawNtp 给直通的原始包算 NTP 时间：音视频的 RTP 时间戳起点各自随机，不能直接当作同一条时间轴，
// 否则播放端按 RTCP SR 对齐音视频时会差出很大的偏移。上游发过 SR 就按 SR 对齐，没有就以首包到达的本地时间为基准。
func (r *clientReceiver) rawNtp(m *description.Media, f format.Format, pkt *pion.Packet) uint64 {
	n := r.rawNTP[pkt.PayloadType]
	if n == nil {
		if r.rawNTP == nil {
			r.rawNTP = map[uint8]*media.NtpStamp{}
		}
		n = &media.NtpStamp{}
		r.rawNTP[pkt.PayloadType] = n
	}
	if r.c != nil {
		if at, ok := r.c.PacketNTP(m, pkt); ok {
			n.SetNtpStamp(pkt.Timestamp, uint64(at.UnixMilli()))
		}
	}
	return n.NtpStamp(pkt.Timestamp, uint32(f.ClockRate()))
}

// convert 按毫秒解包并交给复用器，返回这个包是不是新一组关键帧的开头。
func (r *clientReceiver) convert(t *clientTrack, m *description.Media, f format.Format, pkt *pion.Packet) bool {
	// 丢包统计只看原始到达情况，放在时钟同步之前，第一批没有 NTP 的包也要算。
	t.recv.OnRTP(pkt.SequenceNumber, pkt.Timestamp, 0, uint32(f.ClockRate()), pkt.MarshalSize())
	if !t.started {
		t.first, t.started = pkt.Timestamp, true
	}
	r.control.progress.Store(uint32(uint64(pkt.Timestamp-t.first) * 1000 / uint64(f.ClockRate())))
	pts, ok := r.c.PacketPTS(m, pkt)
	if !ok {
		return false
	}
	data := make([]byte, 4+pkt.MarshalSize())
	if _, err := pkt.MarshalTo(data[4:]); err != nil {
		r.cancel(err)
		return false
	}
	p := &rtp.Packet{Data: data, NtpStamp: uint64(max(0, pts)) * 1000 / uint64(f.ClockRate()), SampleRate: uint32(f.ClockRate()), Type: t.track.Codec().TrackType()}
	var frames []media.Frame
	start := false
	if t.video != nil {
		frames, start = t.video(p)
		if start {
			r.mux.Flush()
		}
	} else {
		frames = t.audio.Input(p)
	}
	r.writeFrames(t, frames, pkt.Marker)
	return start
}

// writeFrames 处理帧内参数集，收到完整访问单元后及时交付视频。
func (r *clientReceiver) writeFrames(t *clientTrack, frames []media.Frame, marker bool) {
	for _, frame := range frames {
		if frame.IsConfig() {
			ready := t.track.Ready()
			if _, err := t.track.Input(frame); err != nil {
				r.cancel(err)
				return
			}
			if !ready && t.track.Ready() {
				r.mux.RemakeConfig(rtmp.TypeVideo)
			}
			continue
		}
		if err := r.mux.OnFrame(frame); err != nil {
			r.cancel(err)
			return
		}
	}
	if t.video != nil && marker {
		r.mux.Flush()
	}
}

// LossRate 返回某类轨道从开始拉流以来的累计丢包比例（0 到 1，不是百分数），用于 getMediaInfo。
// 还没连上、没有任何轨道时是 0，和官方一致。
func (p *Puller) LossRate(t media.TrackType) float32 {
	if r := p.receiver.Load(); r != nil {
		return r.lossRate(t)
	}
	return 0
}

// lossRate 按轨道类型找第一条轨道算累计丢包比例；没有这个类型但只有一条轨道时用那一条，
// 有多条却没有这个类型时把所有轨道加在一起算。没有应收的包时是 0。
func (r *clientReceiver) lossRate(t media.TrackType) float32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	picked := r.order
	if i := slices.IndexFunc(r.order, func(c *clientTrack) bool { return c.trackType() == t }); i >= 0 {
		picked = r.order[i : i+1]
	} else if len(r.order) == 1 {
		picked = r.order
	}
	var lost, expected uint64
	for _, c := range picked {
		lost += c.recv.Lost()
		expected += c.recv.Expected()
	}
	if expected == 0 {
		return 0
	}
	return float32(float64(lost) / float64(expected))
}
