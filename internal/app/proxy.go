package app

import (
	"context"
	"errors"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/flv"
	"github.com/gowvp/go-zlmediakit/internal/hlsplayer"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
	"github.com/gowvp/go-zlmediakit/internal/webrtc"
	"net/url"
	"strings"
)

// registry 让代理与 RTMP 监听共用登记表，先播放后建流的连接也能被唤醒。
func (env rtmpEnv) registry() *rtmpmedia.Registry {
	return rtmpmedia.NewServiceRegistry(func() rtmpmedia.Config { return rtmpmedia.ConfigFrom(env.cfg.Snapshot()) },
		rtmpmedia.Services{Hooks: env.hooks, Media: env.media, HLS: env.hls, HLSFMP4: env.hlsFMP4, MP4: env.mp4})
}

// newProxies 每次重连创建独立协议客户端和写入权，避免复用已经关闭的媒体环。
func newProxies(reg *rtmpmedia.Registry, cfg *config.Config) *proxy.Manager {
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
			puller = newHTTPPuller(u, opt.URL)
			if puller == nil {
				return nil, nil, errors.New("not supported play schema:" + opt.URL)
			}
		default:
			return nil, nil, errors.New("not supported play schema:" + opt.URL)
		}
		pub, err := reg.PublishProxy(opt.MediaTuple, opt.URL, opt.Protocol, stop)
		if err != nil {
			return nil, nil, err
		}
		if player, ok := puller.(*rtmp.Puller); ok {
			player.Connected = pub.SetPullPeer
		}
		return puller, proxyOutput{pub}, nil
	})
}

// newHTTPPuller 只用路径识别协议，拉流时仍传递带签名和参数的完整地址。
func newHTTPPuller(u *url.URL, raw string) proxy.Puller {
	path := strings.ToLower(u.Path)
	switch {
	case strings.HasSuffix(path, ".m3u8"):
		return hlsplayer.NewHLSPuller(raw, nil)
	case strings.HasSuffix(path, ".ts"):
		return hlsplayer.NewHTTPPuller(raw, nil)
	case strings.HasSuffix(path, ".flv"):
		return httpPull(raw)
	default:
		return nil
	}
}

type proxyOutput struct{ *rtmpmedia.Publisher }

// WritePacket 补全 RTMP 的消息通道信息，媒体层负责解包和协议输出。
func (o proxyOutput) WritePacket(typ uint8, ts uint32, b []byte) error {
	return o.Publisher.WritePacket(rtmp.NewForwardedPacket(typ, b, ts))
}

// Close 断流后立即注销，重连由代理生命周期独立管理。
func (o proxyOutput) Close() error { o.Stop(0); return nil }

type httpPull string

// Run 从真实 HTTP 响应解析 FLV，未识别的媒体格式必须返回错误。
func (h httpPull) Run(ctx context.Context, sink proxy.MediaSink) error {
	return flv.NewPlayer(nil).Play(ctx, string(h), func(p *rtmp.Packet) error {
		if p.Type != rtmp.TypeData {
			return sink.WritePacket(p.Type, p.Timestamp, p.Payload)
		}
		values, err := rtmp.DecodeAMF0(p.Payload)
		if err != nil {
			return err
		}
		if len(values) >= 2 && values[len(values)-2] == "onMetaData" {
			return sink.SetMetaData(values[len(values)-1])
		}
		return nil
	})
}
