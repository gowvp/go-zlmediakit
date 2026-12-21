package rtsp

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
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
	// RTPType 按代理参数取值，0 走 TCP，1 先试 UDP，2 请求组播。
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
	case 1: // 库在收不到 UDP 包时自动切回 TCP。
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

// receiveStream 用原始 SDP 确定配置帧和媒体类型，库负责会话、重排、反馈和保活。
func (p *Puller) receiveStream(control *clientControl, u *base.URL, sink proxy.MediaSink, cancel context.CancelCauseFunc) error {
	c := control.client
	desc, res, err := c.Describe(u)
	if err != nil {
		return err
	}
	receiver := &clientReceiver{c: c, control: control, cancel: cancel, tracks: make(map[uint8]*clientTrack)}
	receiver.mux = rtmpmedia.NewMuxer(rtmpmedia.Config{DirectProxy: true}, func(pkt *rtmp.Packet) {
		if err := sink.WritePacket(pkt.Type, pkt.Timestamp, pkt.Payload); err != nil {
			cancel(err)
		}
	})
	if err := p.publishReceiver(receiver, res.Body); err != nil {
		return err
	}
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		return err
	}
	if err := sink.SetMetaData(receiver.mux.Metadata()); err != nil {
		return err
	}
	receiver.mux.OnTracksDone()
	c.OnPacketRTPAny(receiver.packet)
	if _, err := c.Play(nil); err != nil {
		return err
	}
	p.control.Store(control)
	return c.Wait()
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
	// order 按 SDP 里的顺序保存轨道，丢包率按轨道类型找第一条。
	order []*clientTrack
}

type clientTrack struct {
	track media.Track
	// recv 统计这一路收到的 RTP 序号，用来算累计丢包率。
	recv    *rtp.RecvContext
	first   uint32
	started bool
	video   func(*rtp.Packet) ([]media.Frame, bool)
	audio   *rtp.AACDecoder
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
		tr, err := s.DecodeTrack(info.CodecID)
		if err != nil {
			return err
		}
		if tr == nil {
			continue
		}
		t := &clientTrack{track: tr, recv: rtp.NewRecvContext(nil)}
		switch tr.Codec() {
		case media.CodecH264:
			t.video = rtp.NewH264Decoder().Input
		case media.CodecH265:
			t.video = rtp.NewH265Decoder().Input
		case media.CodecAAC:
			t.audio = rtp.NewAACDecoder()
		default:
			continue
		}
		r.tracks[uint8(s.PT)] = t
		r.order = append(r.order, t)
		r.mux.OnTrack(tr)
	}
	if len(r.tracks) == 0 {
		return errors.New("rtsp: 没有可用的音视频轨道")
	}
	return nil
}

// packet 让库同步各轨道时钟，再按毫秒解包和复用，避免把原始 RTP 当作视频帧交给代理。
func (r *clientReceiver) packet(m *description.Media, f format.Format, pkt *pion.Packet) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.tracks[pkt.PayloadType]
	if t == nil || f.ClockRate() <= 0 {
		return
	}
	// 丢包统计只看原始到达情况，放在时钟同步之前，第一批没有 NTP 的包也要算。
	t.recv.OnRTP(pkt.SequenceNumber, pkt.Timestamp, 0, uint32(f.ClockRate()), pkt.MarshalSize())
	if !t.started {
		t.first, t.started = pkt.Timestamp, true
	}
	r.control.progress.Store(uint32(uint64(pkt.Timestamp-t.first) * 1000 / uint64(f.ClockRate())))
	pts, ok := r.c.PacketPTS(m, pkt)
	if !ok {
		return
	}
	data := make([]byte, 4+pkt.MarshalSize())
	if _, err := pkt.MarshalTo(data[4:]); err != nil {
		r.cancel(err)
		return
	}
	p := &rtp.Packet{Data: data, NtpStamp: uint64(max(0, pts)) * 1000 / uint64(f.ClockRate()), SampleRate: uint32(f.ClockRate()), Type: t.track.Codec().TrackType()}
	var frames []media.Frame
	if t.video != nil {
		var start bool
		frames, start = t.video(p)
		if start {
			r.mux.Flush()
		}
	} else {
		frames = t.audio.Input(p)
	}
	r.writeFrames(t, frames, pkt.Marker)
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
	if i := slices.IndexFunc(r.order, func(c *clientTrack) bool { return c.track.Codec().TrackType() == t }); i >= 0 {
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
