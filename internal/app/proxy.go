package app

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/flv"
	"github.com/gowvp/go-zlmediakit/internal/hlsplayer"
	"github.com/gowvp/go-zlmediakit/internal/httpclient"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
	"github.com/gowvp/go-zlmediakit/internal/rtspserver"
	"github.com/gowvp/go-zlmediakit/internal/stat"
	"github.com/gowvp/go-zlmediakit/internal/webrtc"
)

// resetWhenRePlay 在断线和重连两次取值，允许等待期间更新策略。
const resetWhenRePlay = "general.resetWhenRePlay"

// registry 让代理与 RTMP 监听共用登记表，先播放后建流的连接也能被唤醒。
func (env rtmpEnv) registry() *rtmpmedia.Registry {
	return rtmpmedia.NewServiceRegistry(func() rtmpmedia.Config { return rtmpmedia.ConfigFrom(env.cfg.Snapshot()) },
		rtmpmedia.Services{
			Hooks: env.hooks, Media: env.media, HLS: env.hls, HLSFMP4: env.hlsFMP4, MP4: env.mp4,
			DirectProxy: func() bool { return env.cfg.Snapshot().Bool("rtmp.directProxy") },
		})
}

// newProxies 每次重连创建独立的协议客户端，按断线时的设置接回已有转换输出。
func newProxies(reg *rtmpmedia.Registry, cfg *config.Config, stats *stat.Registry) *proxy.Manager {
	return proxy.NewManager(func(opt proxy.Options, stop func()) (proxy.Puller, proxy.Output, error) {
		var puller proxy.Puller
		u, err := url.Parse(opt.URL)
		if err != nil {
			return nil, nil, err
		}
		switch u.Scheme {
		case "webrtc", "webrtcs":
			puller = &webrtc.Puller{URL: opt.URL, Config: cfg.Snapshot()}
		case "rtsp", "rtsps":
			p := rtsp.NewPuller(opt.URL)
			p.RTPType = opt.RTPType
			puller = p
		case "rtmp", "rtmps":
			puller = rtmp.NewPuller(opt.URL)
		case "http", "https":
			puller = newHTTPPuller(u, opt.URL, stats)
			if puller == nil {
				return nil, nil, errors.New("not supported play schema:" + opt.URL)
			}
		default:
			return nil, nil, errors.New("not supported play schema:" + opt.URL)
		}
		out, err := openProxyOutput(reg, cfg, opt, u.Scheme, stop)
		if err != nil {
			return nil, nil, err
		}
		if player, ok := puller.(*rtmp.Puller); ok {
			player.Connected = out.SetPullPeer
		}
		if player, ok := puller.(*rtsp.Puller); ok {
			out.SetLossRate(player.LossRate)
		}
		return puller, out, nil
	})
}

// openProxyOutput 在重试开始时复查配置，等待期间改成重建也能释放原来的流名。
func openProxyOutput(reg *rtmpmedia.Registry, cfg *config.Config, opt proxy.Options, scheme string, stop func()) (*proxyOutput, error) {
	snap := cfg.Snapshot()
	if old, ok := opt.Replay.(*proxyOutput); ok {
		if !snap.Bool(resetWhenRePlay) {
			return old, nil
		}
		old.Stop(0)
	}
	pub, err := reg.PublishProxy(opt.MediaTuple, opt.URL, opt.Protocol, stop)
	if err != nil {
		return nil, err
	}
	out := &proxyOutput{Publisher: pub, cfg: cfg, tuple: opt.MediaTuple}
	switch scheme {
	case "rtsp", "rtsps":
		if opt.Protocol.EnableRTSP && snap.Bool("rtsp.directProxy") {
			out.direct = media.SchemaRTSP
		}
	case "rtmp", "rtmps":
		if opt.Protocol.EnableRTMP && snap.Bool("rtmp.directProxy") {
			out.direct = media.SchemaRTMP
		}
	}
	return out, nil
}

// newHTTPPuller 只用路径识别协议，拉流时仍传递带签名和参数的完整地址。
func newHTTPPuller(u *url.URL, raw string, stats *stat.Registry) proxy.Puller {
	client := httpclient.New()
	client.Stats = stats
	path := strings.ToLower(u.Path)
	switch {
	case strings.HasSuffix(path, ".m3u8"):
		return hlsplayer.NewHLSPuller(raw, client)
	case strings.HasSuffix(path, ".ts"):
		return hlsplayer.NewHTTPPuller(raw, client)
	case strings.HasSuffix(path, ".flv"):
		base, ok := http.DefaultTransport.(*http.Transport)
		if !ok || base.DialContext == nil {
			return httpPull{raw: raw, client: http.DefaultClient}
		}
		tr := base.Clone()
		tr.DialContext = netx.TrackDial(tr.DialContext, stats)
		return httpPull{raw: raw, client: &http.Client{Transport: tr}}
	default:
		return nil
	}
}

type proxyOutput struct {
	*rtmpmedia.Publisher
	cfg    *config.Config
	direct string
	tuple  media.MediaTuple
	// raw 是 rtsp.directProxy 直通时当前这次连接的原始 RTSP 输出，每次连上上游重新创建。
	raw atomic.Pointer[rtspserver.RawStream]
}

// WantRTP 只有 RTSP 拉流并且 rtsp.directProxy 打开、代理允许 RTSP 输出时，才让拉流器直通原始 RTP。
func (o *proxyOutput) WantRTP() bool { return o.direct == media.SchemaRTSP }

// SetSDP 按这次连接拿到的上游 SDP 创建原始 RTSP 输出，并替换转封装生成的 rtsp 输出；
// 重连时上游轨道可能变化，所以每次都新建，旧的在断线时已关闭。
func (o *proxyOutput) SetSDP(sdp string) error {
	raw, err := rtspserver.NewRawStream(o.tuple, o.cfg.Snapshot().Bool("general.enableVhost"), sdp)
	if err != nil {
		return err
	}
	o.raw.Store(raw)
	o.SetRawRTSP(raw.Source, raw.Close)
	return nil
}

// WriteRTP 把上游原始 RTP 包写进当前的原始 RTSP 输出，还没有建立输出时丢弃。
func (o *proxyOutput) WriteRTP(p *rtp.Packet, key bool) {
	if raw := o.raw.Load(); raw != nil {
		raw.Write(p, key)
	}
}

// Detach 每次断线重新读取配置，重试期间只有转换输出可以保留。
func (o *proxyOutput) Detach() bool {
	return !o.cfg.Snapshot().Bool(resetWhenRePlay) && o.DetachProxy(o.direct)
}

// WritePacket 补全 RTMP 的消息通道信息，媒体层负责解包和协议输出。
func (o *proxyOutput) WritePacket(typ uint8, ts uint32, b []byte) error {
	return o.WriteProxyPacket(rtmp.NewForwardedPacket(typ, b, ts))
}

// Close 仅在不再复用时注销，主动删除和重试耗尽都立即释放发布权。
func (o *proxyOutput) Close() error { o.Stop(0); return nil }

type httpPull struct {
	raw    string
	client *http.Client
}

// Run 从真实 HTTP 响应解析 FLV，未识别的媒体格式必须返回错误。
func (h httpPull) Run(ctx context.Context, sink proxy.MediaSink) error {
	player := flv.NewPlayer(h.client)
	player.OnBodyRead = func(n int) { proxy.CountPullBody(sink, n) }
	return player.Play(ctx, h.raw, func(p *rtmp.Packet) error {
		if p.Type != rtmp.TypeData {
			return sink.WritePacket(p.Type, p.Timestamp, p.PayloadBytes())
		}
		values, err := rtmp.DecodeAMF0(p.PayloadBytes())
		if err != nil {
			return err
		}
		if len(values) >= 2 && values[len(values)-2] == "onMetaData" {
			return sink.SetMetaData(values[len(values)-1])
		}
		return nil
	})
}
