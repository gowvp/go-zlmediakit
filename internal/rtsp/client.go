package rtsp

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/headers"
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
	client  atomic.Pointer[gortsplib.Client]
	seeking atomic.Bool
	seekMu  sync.Mutex
	// RTPType 按代理参数取值，0 走 TCP，1 先试 UDP，2 请求组播。
	RTPType int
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
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.address(), ReadTimeout: mediaTimeout, WriteTimeout: clientTimeout, UserAgent: version.ServerName(), OnRequest: p.playerRequest}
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
	p.client.Store(c)
	defer p.client.Store(nil)
	err = receiveStream(c, u.uri, sink, cancel)
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

// SeekTo 先暂停再携带 NPT 范围重新播放，串行处理并发定位以免交叉发送。
func (p *Puller) SeekTo(ms uint32) error {
	p.seekMu.Lock()
	defer p.seekMu.Unlock()
	c := p.client.Load()
	if c == nil {
		return errors.New("rtsp: not playing")
	}
	if _, err := c.Pause(); err != nil {
		return err
	}
	p.seeking.Store(true)
	defer p.seeking.Store(false)
	_, err := c.Play(&headers.Range{Value: &headers.RangeNPT{Start: time.Duration(ms) * time.Millisecond}})
	return err
}

// playerRequest 按官方 TCP 握手金样修正库默认的模式和首次播放范围。
func (p *Puller) playerRequest(req *base.Request) {
	switch req.Method {
	case base.Setup:
		h := req.Header["Transport"]
		if len(h) > 0 && !strings.Contains(h[0], "mode=") {
			h[0] += `;mode="PLAY"`
		}
	case base.Play:
		if !p.seeking.Load() {
			delete(req.Header, "Range")
		}
	}
}

// receiveStream 用原始 SDP 确定配置帧和媒体类型，库负责会话、重排、反馈和保活。
func receiveStream(c *gortsplib.Client, u *base.URL, sink proxy.MediaSink, cancel context.CancelCauseFunc) error {
	desc, res, err := c.Describe(u)
	if err != nil {
		return err
	}
	receiver := &clientReceiver{c: c, cancel: cancel, tracks: make(map[uint8]*clientTrack)}
	receiver.mux = rtmpmedia.NewMuxer(rtmpmedia.Config{DirectProxy: true}, func(pkt *rtmp.Packet) {
		if err := sink.WritePacket(pkt.Type, pkt.Timestamp, pkt.Payload); err != nil {
			cancel(err)
		}
	})
	if err := receiver.configure(res.Body); err != nil {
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
	return c.Wait()
}

// clientReceiver 串行写入同一媒体源，UDP 的不同轨道回调可以来自不同协程。
type clientReceiver struct {
	mu     sync.Mutex
	c      *gortsplib.Client
	cancel context.CancelCauseFunc
	mux    *rtmpmedia.Muxer
	tracks map[uint8]*clientTrack
}

type clientTrack struct {
	track media.Track
	video func(*rtp.Packet) ([]media.Frame, bool)
	audio *rtp.AACDecoder
}

// configure 用已验证的 SDP 解析器还原参数集，忽略不参与转协议的轨道。
func (r *clientReceiver) configure(body []byte) error {
	for _, s := range ParseSDP(string(body)).AvailableTracks() {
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
		t := &clientTrack{track: tr}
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
