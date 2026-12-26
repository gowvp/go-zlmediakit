// Package app 是 MediaServer 进程的启动与退出流程：解析命令行、初始化日志、加载配置和证书、
// 创建各个服务并监听端口、响应退出和重新加载信号，对外效果和官方版的 main 一致。
package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/cli"
	"github.com/gowvp/go-zlmediakit/internal/cluster"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/ffmpeg"
	"github.com/gowvp/go-zlmediakit/internal/hls"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpclient"
	"github.com/gowvp/go-zlmediakit/internal/httpcookie"
	"github.com/gowvp/go-zlmediakit/internal/httpfile"
	"github.com/gowvp/go-zlmediakit/internal/httplive"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/loadgroup"
	"github.com/gowvp/go-zlmediakit/internal/logx"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/record"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver"
	"github.com/gowvp/go-zlmediakit/internal/rtspserver"
	"github.com/gowvp/go-zlmediakit/internal/shell"
	"github.com/gowvp/go-zlmediakit/internal/stat"
	"github.com/gowvp/go-zlmediakit/internal/tlsconf"
	"github.com/gowvp/go-zlmediakit/internal/version"
	"github.com/gowvp/go-zlmediakit/internal/vod"
	"github.com/gowvp/go-zlmediakit/internal/webapi"
	"github.com/gowvp/go-zlmediakit/internal/webrtc"
)

const (
	// exitFailure 是启动失败时的退出码，对应官方版 main 返回 -1。
	exitFailure = 255

	// exitHookTimeout 是退出时发送 on_server_exited 最长等待多久，超时就放弃，不拖住进程退出。
	exitHookTimeout = 3 * time.Second

	// failedStartPause 是监听失败后、退出之前的停顿，让日志有时间写出来，也和官方版一致。
	failedStartPause = time.Second

	// cookieSweepInterval 是清理过期 Cookie 的间隔，和官方版一致：过期的 HLS 播放会话靠它结束统计。
	cookieSweepInterval = 10 * time.Second

	// eventPoolPrefix 和 workPoolPrefix 是两组协程分组的名字前缀，和官方版线程名一致。
	eventPoolPrefix = "event poller "
	workPoolPrefix  = "work poller "
)

// Main 是 MediaServer 的入口逻辑：args 是不含程序名的命令行参数，console 是标准输出。
// 返回进程退出码。
func Main(args []string, console io.Writer) int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(console, err)
		return exitFailure
	}
	opts, out := cli.Parse(args, cli.Env{ExeDir: filepath.Dir(exe) + string(os.PathSeparator), CPUs: runtime.NumCPU()})
	if out != nil {
		if _, err := io.WriteString(console, out.Out); err != nil {
			return exitFailure
		}
		return out.Code
	}
	logger, closer, logErr := logx.New(logx.Options{
		Level: opts.Level, Dir: opts.LogDir, MaxDay: opts.MaxDay,
		MaxSlice: opts.LogSlice, MaxSizeMB: opts.LogSizeMB, Console: console,
	})
	defer func() {
		if err := closer.Close(); err != nil {
			fmt.Fprintln(console, "关闭日志文件失败:", err)
		}
	}()
	slog.SetDefault(logger)
	if logErr != nil {
		slog.Warn("日志文件不可用，只输出到控制台", "err", logErr)
	}
	return runProcess(args, opts, exe)
}

// runProcess 处理守护模式，再运行服务；守护模式下第一次启动失败时通知父进程一起退出。
func runProcess(args []string, opts cli.Options, exe string) int {
	notifyParent := false
	if opts.Daemon {
		child, first, code := daemonize(args)
		if !child {
			return code
		}
		notifyParent = first
	}
	code := run(opts, exe)
	if code != 0 && notifyParent {
		killParent()
	}
	return code
}

// prepare 读配置文件（缺失时写出默认配置）、保证 api.secret 不是默认值，并加载证书。
// 这几步失败都只记日志不退出，和官方版一致。
func prepare(opts cli.Options) (*config.Config, *tlsconf.Store) {
	cfg := config.New()
	if _, err := cfg.Load(opts.Config); err != nil {
		slog.Warn("写出默认配置失败", "path", opts.Config, "err", err)
	}
	if changed, err := cfg.EnsureSecret(opts.Config); err != nil {
		slog.Warn("保存新的 api.secret 失败", "path", opts.Config, "err", err)
	} else if changed {
		slog.Warn("api.secret 无效，已改成随机值并保存", "path", opts.Config)
	}
	store := tlsconf.NewStore()
	if _, err := store.LoadPath(opts.SSL); err != nil {
		slog.Warn("加载证书失败", "path", opts.SSL, "err", err)
	}
	return cfg, store
}

// run 完成启动、等待退出信号、有序关闭的全过程，返回退出码。
// 允许超长：需要串行完成各模块初始化、Hook启动与服务监听。
func run(opts cli.Options, exe string) int {
	slog.Info(version.ServerName())
	cfg, store := prepare(opts)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runService(ctx, stop, opts, exe, cfg, store, nil); err != nil {
		slog.Error("Start server failed", "err", err)
		time.Sleep(failedStartPause)
		return exitFailure
	}
	return 0
}

// runService 让独立进程和进程内服务共用媒体监听及清理；信号和进程日志仍由 CLI 单独管理。
// 允许超长：所有协议初始化和回收在同一生命周期配对。
func runService(ctx context.Context, stop context.CancelFunc, opts cli.Options, exe string, cfg *config.Config, store *tlsconf.Store, embedded *EmbeddedRuntime) error {
	stats := stat.NewRegistry()
	eventPool := loadgroup.NewPool(opts.Threads, eventPoolPrefix)
	workPool := loadgroup.NewPool(opts.Threads, workPoolPrefix)
	hs := httpx.New(cfg)
	admin := hs
	if embedded != nil {
		admin = httpx.New(cfg)
		defer closeHTTP(admin)
	}
	defer closeHTTP(hs)
	defer stop()
	client := httpclient.New()
	client.Stats = stats
	hc := hook.New(cfg, client)
	reg := media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfigFrom(cfg.Snapshot()) })
	sessions := netx.NewRegistry()
	reg.Stats, sessions.Stats = stats, stats
	hlsSvc, mp4 := newMediaPlane(cfg, reg, hc, exe)
	rtc, err := webrtc.Listen(cfg, stats)
	if err != nil {
		return fmt.Errorf("启动 WebRTC 监听失败: %w", err)
	}
	defer rtc.Close()
	rtc.Sessions = sessions
	rooms := webrtc.NewRoomManager(ctx, cfg)
	closeSignaling, err := rooms.OpenListeners(store.ServerConfig(), stats)
	if err != nil {
		return fmt.Errorf("启动 WebRTC 信令监听失败: %w", err)
	}
	defer closeSignaling()
	cookies := startCookies(ctx)
	httpfile.New(hs, cfg, cookies, hc, filepath.ToSlash(filepath.Dir(exe))).SetHLS(hlsSvc)
	httplive.New(hs, cfg, hc, reg)
	sources := ffmpeg.NewSourceManager(cfg)
	defer sources.Close()
	env := rtmpEnv{cfg: cfg, store: store, hls: hlsSvc.OutputFactory(), hlsFMP4: hlsSvc.FMP4Factory(), mp4: mp4, hooks: hc, media: reg, sessions: sessions, pool: eventPool}
	streams := env.registry()
	outputs := map[media.OutputKind]media.OutputFactory{
		media.OutputRTMP: streams.RTCOutput, media.OutputHLS: env.hls,
		media.OutputHLSFMP4: env.hlsFMP4, media.OutputMP4: mp4,
	}
	snap := cfg.Snapshot()
	rtpMgr := rtpserver.NewManager(&rtpserver.Env{
		Config: cfg, Registry: reg, Hooks: hc, Sessions: sessions, Outputs: outputs,
		RTC: snap.Uint16(webrtc.KeyPort) != 0 || snap.Uint16(webrtc.KeyTCPPort) != 0,
	})
	defer rtpMgr.CloseAll()
	reg.LoadVOD = vod.Demand(ctx, cfg, streams, filepath.ToSlash(filepath.Dir(exe)))
	proxies := newProxies(streams, cfg, stats)
	proxies.Stats = stats
	defer proxies.Close()
	stopOrigins := cluster.Bind(reg, cfg, proxies.AddStreamProxy)
	defer stopOrigins()
	apiOptions := webapi.Options{
		Proxy:      proxies,
		LoadMP4:    vod.Loader(ctx, streams),
		FFmpeg:     sources,
		PushCtx:    ctx,
		Rooms:      rooms,
		RTCOutputs: outputs,
		Config:     cfg, ConfigPath: opts.Config, Stats: stats, Media: reg, Sessions: sessions, RTP: rtpMgr, RTC: rtc, Cookies: cookies, Hooks: hc,
		EventPool: eventPool, WorkPool: workPool, ExePath: exe, ExeDir: filepath.Dir(exe), Restart: stop,
	}
	if embedded != nil {
		apiOptions.MediaHTTP = hs
		// 进程重启属于宿主；管理 API 不得代替 Owl 停止或重启服务。
		apiOptions.Restart = nil
	}
	_, err = webapi.New(admin, apiOptions)
	if err != nil {
		return fmt.Errorf("创建 HTTP API 失败: %w", err)
	}
	stopBind := hc.BindMedia(ctx, reg)
	stopBind = sync.OnceFunc(stopBind)
	defer stopBind()

	shellSrv := shell.NewServer(ctx, shell.Options{
		Config:   cfg,
		Auth:     hc,
		Media:    reg,
		Sessions: sessions,
		Groups:   eventPool,
	})

	err = startListeners(env, hs, rtpMgr)
	if err == nil {
		err = startShell(cfg, shellSrv)
	}
	var rtmpSvc *rtmpService
	if err == nil {
		rtmpSvc, err = startRTMP(env, streams)
	}
	var rtspClosers []io.Closer
	if err == nil {
		rtspClosers, err = listenRTSP(env, streams)
	}
	stopMedia := sync.OnceFunc(func() {
		closeClosers(rtspClosers)
		if err := shellSrv.Close(); err != nil {
			slog.Warn("关闭 Shell 失败", "err", err)
		}
		if err := rtmpSvc.Close(); err != nil {
			slog.Warn("关闭 RTMP 失败", "err", err)
		}
	})
	defer stopMedia()
	if err != nil {
		return err
	}
	keepaliveStats := func() map[string]any { return statsData(stats) }
	var stopKeepalive func()
	if embedded == nil {
		stopKeepalive = hc.StartKeepalive(ctx, keepaliveStats)
	} else {
		stopKeepalive = hc.StartReloadableKeepalive(ctx, keepaliveStats)
	}
	defer stopKeepalive()
	if embedded != nil {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return fmt.Errorf("监听管理 API 失败: %w", err)
		}
		defer closeAll([]net.Listener{ln})
		go serve(admin, ln)
		embedded.Ready(EmbeddedReady{
			APIAddr: ln.Addr().String(), Secret: snap.Get("api.secret"),
			MediaHTTPPort: snap.Int("http.port"), MediaHTTPSPort: snap.Int("http.sslport"),
		})
	}
	go hc.ServerStarted(ctx)
	if embedded == nil {
		waitAndReload(ctx, cfg, store, opts)
	} else {
		<-ctx.Done()
	}
	stopMedia()
	closeSignaling()
	closeHTTP(admin)
	rtpMgr.CloseAll()
	stopBind()
	shutdown(hs, hc, stopKeepalive)
	return nil
}

// startCookies 创建 Cookie 管理器，并在后台定期清理过期的 Cookie：
// 过期的 HLS 播放会话靠这个清理来结束统计、发 on_flow_report。ctx 结束后清理停止。
func startCookies(ctx context.Context) *httpcookie.Manager {
	cookies := httpcookie.New(nil)
	go cookies.Run(ctx, cookieSweepInterval)
	return cookies
}

// newMediaPlane 创建各推流协议共用的切片和录像服务，保证写入路径和 HTTP 播放路径一致。
func newMediaPlane(cfg *config.Config, reg *media.Registry, hc *hook.Client, exe string) (*hls.Service, media.OutputFactory) {
	exeDir := filepath.ToSlash(filepath.Dir(exe))
	env := &hls.Env{
		Config: cfg, Registry: reg, Hooks: hc,
		AbsolutePath: func(rel, root string) string { return httpfile.AbsolutePath(rel, root, exeDir) },
	}
	mp4 := (&record.Env{Config: cfg, Hooks: hc, AbsolutePath: env.AbsolutePath}).Factory()
	return hls.NewService(env), mp4
}

// statsData 把对象计数整理成 keepalive 的 data 字段。
func statsData(stats *stat.Registry) map[string]any {
	data := map[string]any{}
	for k, v := range stats.Snapshot() {
		data[k] = v
	}
	return data
}

// startListeners 按配置依次启动各个监听服务：HTTP/HTTPS，再是 RTP。
func startListeners(env rtmpEnv, hs *httpx.Server, rtpMgr *rtpserver.Manager) error {
	cfg := env.cfg
	if err := listenHTTP(cfg, env.store, hs, env.pool, env.sessions); err != nil {
		return err
	}
	snap := cfg.Snapshot()
	ip := snap.Get("general.listen_ip")
	if port := snap.Uint16("rtp_proxy.port"); port != 0 {
		if err := rtpMgr.StartDefault(ip, port); err != nil {
			return err
		}
	}
	return nil
}

// startShell 按 shell.port 启动 Shell 调试服务；端口是 0（默认）表示不监听。
// 端口读成无符号 16 位整数，和官方版一致：超过 65535 当 0 处理，负数按补码回绕。
func startShell(cfg *config.Config, shellSrv *shell.Server) error {
	snap := cfg.Snapshot()
	port := snap.Uint16("shell.port")
	if port == 0 {
		return nil
	}
	return shellSrv.Start(snap.Get("general.listen_ip"), int(port))
}

// listenHTTP 按配置监听 HTTP 和 HTTPS 端口（端口为 0 表示不监听），任何一个监听失败都返回错误。
// 监听器和接受到的每条连接都登记进负载统计分组，getThreadsLoad 的 fd_count 才能反映 HTTP 连接；
// HTTPS 的登记放在 TLS 层下面，统计的是底层 TCP 连接。
func listenHTTP(cfg *config.Config, store *tlsconf.Store, hs *httpx.Server, pool *loadgroup.Pool, sessions *netx.Registry) error {
	snap := cfg.Snapshot()
	ip := snap.Get("general.listen_ip")
	var lns []net.Listener
	if port := snap.Int("http.port"); port != 0 {
		ln, err := listen(ip, port)
		if err != nil {
			return err
		}
		lns = append(lns, netx.SessionListener(netx.TrackListener(ln, pool, sessions.Stats), sessions, httplive.SessionKind))
	}
	if port := snap.Int("http.sslport"); port != 0 {
		ln, err := listen(ip, port)
		if err != nil {
			closeAll(lns)
			return err
		}
		lns = append(lns, tls.NewListener(netx.SessionListener(netx.TrackListener(ln, pool, sessions.Stats), sessions, httplive.SecureSessionKind), store.ServerConfig()))
	}
	for _, ln := range lns {
		go serve(hs, ln)
	}
	return nil
}

// listen 在 ip:port 上监听 TCP。
func listen(ip string, port int) (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort(ip, strconv.Itoa(port)))
}

// closeAll 关闭一批监听器，用于启动中途失败时撤销已经打开的监听。
func closeAll(lns []net.Listener) {
	for _, ln := range lns {
		_ = ln.Close() // 尽力清理：启动失败后撤销已打开的监听
	}
}

// listenRTSP 共用进程的会话表和输出工厂，确保两个监听端口之间也能推拉。
// 允许超长：两个端口的监听、TLS 和失败清理在同一处配对。
func listenRTSP(env rtmpEnv, streams *rtmpmedia.Registry) ([]io.Closer, error) {
	snap := env.cfg.Snapshot()
	groups := rtspserver.NewMulticast(env.cfg)
	outputs := map[media.OutputKind]media.OutputFactory{media.OutputRTMP: streams.RTCOutput, media.OutputHLS: env.hls, media.OutputHLSFMP4: env.hlsFMP4, media.OutputMP4: env.mp4}
	var closers []io.Closer
	for _, key := range []string{"rtsp.port", "rtsp.sslport"} {
		port := snap.Uint16(key)
		if port == 0 {
			continue
		}
		ln, err := listen(snap.Get("general.listen_ip"), int(port))
		if err != nil {
			closeClosers(append(closers, groups))
			return nil, err
		}
		secure := key == "rtsp.sslport"
		if secure {
			ln = tls.NewListener(ln, env.store.ServerConfig())
		}
		srv := rtspserver.NewServer(rtspserver.ServerConfig{
			Multicast: groups, Outputs: outputs,
			Remux: func() bool { return !env.cfg.Snapshot().Bool("rtsp.directProxy") },
			MuxerConfig: func() media.MuxerConfig {
				c := rtmpmedia.ConfigFrom(env.cfg.Snapshot())
				c.Muxer.Sink = c.Sink
				return c.Muxer
			},
			Secure: secure, Media: env.media, Hooks: env.hooks, KeepAliveSeconds: snap.Int("rtsp.keepAliveSecond"),
			HandshakeSeconds: snap.Int("rtsp.handshakeSecond"),
			AuthBasic:        snap.Bool("rtsp.authBasic"), EnableVhost: snap.Bool("general.enableVhost"),
			Transport: snap.Int("rtsp.rtpTransportType"), MaxRTPSize: snap.Uint32("rtp.rtpMaxSize"),
			VideoMTU: snap.Int("rtp.videoMtuSize"), AudioMTU: snap.Int("rtp.audioMtuSize"),
			StapA: snap.Bool("rtp.h264_stap_a"), LowLatency: snap.Bool("rtp.lowLatency"),
			Merge: func() rtspserver.MergeConfig {
				cur := env.cfg.Snapshot()
				return rtspserver.MergeConfig{MergeWriteMS: cur.Int("general.mergeWriteMS"), LowLatency: cur.Bool("rtsp.lowLatency")}
			},
		})
		opt := srv.TCPOptions()
		opt.Groups = env.pool
		tcp := netx.NewTCPServer(env.sessions, opt, srv.Serve)
		closers = append(closers, ln, tcp, srv)
		go func() {
			if err := tcp.Serve(ln); err != nil && !errors.Is(err, net.ErrClosed) {
				slog.Error("RTSP 服务异常结束", "err", err)
			}
		}()
	}
	return append(closers, groups), nil
}

// closeClosers 关闭一批资源句柄。
func closeClosers(closers []io.Closer) {
	for _, c := range closers {
		_ = c.Close() // 尽力清理：启动失败或退出时释放已监听端口
	}
}

// serve 在监听器上跑 HTTP 服务，异常结束只记日志（关闭时返回 nil）。
func serve(hs *httpx.Server, ln net.Listener) {
	if err := hs.Serve(ln); err != nil && !errors.Is(err, net.ErrClosed) {
		slog.Error("HTTP 服务异常结束", "addr", ln.Addr().String(), "err", err)
	}
}

// waitAndReload 阻塞到收到退出信号；期间收到 SIGHUP 就重新加载配置文件和证书。
func waitAndReload(ctx context.Context, cfg *config.Config, store *tlsconf.Store, opts cli.Options) {
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	for {
		select {
		case <-ctx.Done():
			slog.Info("收到退出信号，开始退出")
			return
		case <-hup:
			if _, err := cfg.Load(opts.Config); err != nil {
				slog.Warn("重新加载配置失败", "path", opts.Config, "err", err)
			}
			if _, err := store.LoadPath(opts.SSL); err != nil {
				slog.Warn("重新加载证书失败", "path", opts.SSL, "err", err)
			}
		}
	}
}

// shutdown 先关闭服务和保活定时器，再汇报 on_server_exited（最多等 exitHookTimeout），
// 顺序和官方版一致：服务对象先销毁，最后才发退出回调。
func shutdown(hs *httpx.Server, hc *hook.Client, stopKeepalive func()) {
	stopKeepalive()
	closeHTTP(hs)
	ctx, cancel := context.WithTimeout(context.Background(), exitHookTimeout)
	defer cancel()
	hc.ServerExited(ctx)
	slog.Info("程序退出完毕!")
}

// closeHTTP 统一记录关闭 HTTP 服务时的错误；多次关闭是安全的。
func closeHTTP(hs *httpx.Server) {
	if err := hs.Close(); err != nil {
		slog.Warn("关闭 HTTP 服务出错", "err", err)
	}
}
