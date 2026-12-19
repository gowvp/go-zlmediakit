package app

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/loadgroup"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
	"github.com/gowvp/go-zlmediakit/internal/tlsconf"
)

// rtmpEnv 是创建 RTMP 服务需要的进程级对象，都由 run 创建后传进来。
type rtmpEnv struct {
	cfg      *config.Config
	store    *tlsconf.Store
	hooks    *hook.Client
	media    *media.Registry
	hls      media.OutputFactory
	hlsFMP4  media.OutputFactory
	mp4      media.OutputFactory
	sessions *netx.Registry
	pool     *loadgroup.Pool
}

// rtmpService 是已经启动的 RTMP 和 RTMPS 监听服务。
type rtmpService struct {
	servers   []*netx.TCPServer
	listeners []net.Listener // 单独记下监听器：服务的 goroutine 还没开始接受连接就被关闭时，靠它们释放端口
}

// startRTMP 按配置监听 RTMP（rtmp.port）和 RTMPS（rtmp.sslport）端口，端口是 0 表示不监听。
// 两个端口共用一个登记表，所以同一路流从 RTMP 推、从 RTMPS 拉也能看到。
// 端口读成无符号 16 位整数，和官方版一致：超过 65535 当 0 处理，负数按补码回绕。
// 任何一个监听失败都撤销已经打开的监听并返回错误。
func startRTMP(env rtmpEnv) (*rtmpService, error) {
	reg := rtmpmedia.NewServiceRegistry(
		func() rtmpmedia.Config { return rtmpmedia.ConfigFrom(env.cfg.Snapshot()) },
		rtmpmedia.Services{Hooks: env.hooks, Media: env.media, HLS: env.hls, HLSFMP4: env.hlsFMP4, MP4: env.mp4},
	)
	svc := &rtmpService{}
	snap := env.cfg.Snapshot()
	ip := snap.Get("general.listen_ip")
	for _, p := range []struct {
		key    string
		secure bool
	}{{"rtmp.port", false}, {"rtmp.sslport", true}} {
		port := snap.Uint16(p.key)
		if port == 0 {
			continue
		}
		if err := svc.listen(env, reg, ip, int(port), p.secure); err != nil {
			_ = svc.Close() // 尽力清理：监听失败后撤销已经打开的监听，原始错误已经返回
			return nil, fmt.Errorf("监听 %s 失败: %w", p.key, err)
		}
	}
	return svc, nil
}

// listen 在 ip:port 上开一个 RTMP 监听，secure 为真时在 TCP 上套 TLS（RTMPS），并在后台接受连接。
func (s *rtmpService) listen(env rtmpEnv, reg *rtmpmedia.Registry, ip string, port int, secure bool) error {
	ln, err := listen(ip, port)
	if err != nil {
		return err
	}
	if secure {
		ln = tls.NewListener(ln, env.store.ServerConfig())
	}
	s.listeners = append(s.listeners, ln)
	srv := rtmp.NewServerFunc(func() rtmp.Config { return rtmp.ConfigFrom(env.cfg.Snapshot(), secure) }, reg)
	opts := srv.TCPOptions()
	opts.Groups = env.pool
	tcp := netx.NewTCPServer(env.sessions, opts, srv.Serve)
	s.servers = append(s.servers, tcp)
	go func() {
		if err := tcp.Serve(ln); err != nil && !errors.Is(err, net.ErrClosed) {
			slog.Error("RTMP 服务异常结束", "addr", ln.Addr().String(), "secure", secure, "err", err)
		}
	}()
	return nil
}

// Close 关闭所有监听和已有的 RTMP 连接，返回合并后的关闭错误。可以重复调用，也可以对 nil 调用。
func (s *rtmpService) Close() error {
	if s == nil {
		return nil
	}
	var errs []error
	for _, ln := range s.listeners {
		if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	for _, srv := range s.servers {
		errs = append(errs, srv.Close())
	}
	return errors.Join(errs...)
}
