package harness

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"testing"
	"time"
)

// ErrRemoteNotExist 表示 Server.CopyFrom 要取的远端文件不存在；只有它才能记成“文件不存在”，
// 其余错误（容器没了、docker 不可用）都是用例失败。
var ErrRemoteNotExist = errors.New("远端文件不存在")

// Server 是对照测试台统一的 MediaServer 抽象，测试代码不区分 oracle 与 Go。
type Server interface {
	Target() Target
	Ports() Ports
	Secret() string
	HTTPBaseURL() string
	WorkDir() string
	ConfigPath() string
	Logs() string
	Alive() error
	Close(ctx context.Context) error
	CopyFrom(ctx context.Context, remotePath, localPath string) error
}

// hostPorter 是可选能力：服务不在本机 127.0.0.1 上（外部地址模式）时，用它给出真实的 HTTP host:port。
type hostPorter interface {
	HostPort() string
}

// serverHostPort 返回访问服务 HTTP 端口用的 host:port；自启的服务都在本机回环地址上。
func serverHostPort(srv Server) string {
	if h, ok := srv.(hostPorter); ok {
		return h.HostPort()
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(srv.Ports().HTTP))
}

// StartOptions 控制启动时的配置覆盖、Hook 注入与线程数。
type StartOptions struct {
	// LinuxFFmpeg 让 Go 版也使用官方镜像里的 FFmpeg，供断言 Linux 退出码的用例使用。
	LinuxFFmpeg bool
	// WarmFFmpeg 在服务就绪后先在容器里执行一次 ffmpeg -version，把可执行文件和依赖库读进缓存。
	// 给「1 秒内必须看到 FFmpeg 退出」的用例用：冷启动的第一次执行可能超过 1 秒，
	// 这和被测实现无关，预热不改变请求、断言和观察时间。只对镜像里的服务（官方版或 LinuxFFmpeg）有效。
	WarmFFmpeg bool

	ExtraOverlays []ConfigOverlay
	Hook          *HookServer
	HookNames     []string
	// Threads 是 MediaServer -t 的值；0 表示用 ConformanceThreadCount。
	Threads int
	// EnableShell 为真时把 shell.port 设成端口块里的 Ports.Shell，让 Shell 调试服务监听；
	// 默认保持配置里的 0（不监听）。要改 shell.maxReqSize 等其他项，仍用 ExtraOverlays。
	EnableShell bool
	// EnableRTMPS 在不用 Shell 时复用已映射的端口，避免改变所有测试的默认配置。
	EnableRTMPS bool
	// EnableRTSPS 复用映射好的空闲端口，让镜像内外都能做加密直推。
	EnableRTSPS bool
	// EnableSignaling 复用已映射的 Shell 端口，让两种目标都能接收信令连接。
	EnableSignaling bool
	// SignalingTLS 让同一端口单独验证加密信令，不影响默认的明文测试。
	SignalingTLS bool
	// AdjacentRTC 让 RTC 使用已预留的 Shell 同号 UDP 端口，验证它紧邻常驻 RTP 的情况。
	AdjacentRTC bool
	// EnableTURN 让独立的 TURN 用例复用已映射的 RTC 端口，默认不暴露额外服务。
	EnableTURN bool
}

// threadsOrDefault 返回实际传给 -t 的线程数：没指定（0 或负数）就用固定的 ConformanceThreadCount。
func (o StartOptions) threadsOrDefault() int {
	if o.Threads > 0 {
		return o.Threads
	}
	return ConformanceThreadCount
}

// StartServer 按 ZLM_TARGET 启动对应 MediaServer，并注册 t.Cleanup 自动关闭。
func StartServer(t *testing.T, opt StartOptions) Server {
	t.Helper()
	if staleErr := CleanupStaleContainers(StaleContainerMaxAge); staleErr != nil {
		t.Logf("清理过期容器: %v", staleErr)
	}
	target, err := resolveTarget(t)
	if err != nil {
		t.Fatal(err)
	}
	if target.External() {
		t.Fatalf("ZLM_TARGET=%v 使用已在运行的外部服务，不能自启 MediaServer", target)
	}
	if _, err := RecordingEnabled(target); err != nil {
		t.Fatal(err)
	}
	moduleRoot := ModuleRoot(t)
	base, err := LoadBaseConfig(moduleRoot)
	if err != nil {
		t.Fatal(err)
	}
	if target == TargetOracle || opt.LinuxFFmpeg {
		prepareOracle(t)
	}
	var srv Server
	ports, err := ReservePorts(func(p Ports) error {
		return launchWithPorts(t, target, moduleRoot, base, opt, p, &srv)
	})
	if err != nil {
		t.Fatalf("启动 MediaServer: %v", err)
	}
	registerServerCleanup(t, srv)
	if err := waitServerReady(srv); err != nil {
		t.Fatalf("等待就绪: %v", err)
	}
	warmFFmpeg(t, srv, opt)
	t.Logf("MediaServer 已就绪 target=%v http=%s ports_offset=%d", target, srv.HTTPBaseURL(), ports.BlockOffset)
	return srv
}

// warmFFmpeg 按 opt.WarmFFmpeg 在镜像里的服务上预热 ffmpeg；其他服务没有容器，什么也不做。
func warmFFmpeg(t *testing.T, srv Server, opt StartOptions) {
	t.Helper()
	o, ok := srv.(*oracleServer)
	if !ok || !opt.WarmFFmpeg {
		return
	}
	if err := dockerWarmFFmpeg(o.cid); err != nil {
		t.Fatalf("预热容器里的 ffmpeg: %v", err)
	}
}

// prepareOracle 确认 Docker 可用并拉好官方版镜像；没有 Docker 时跳过用例。
func prepareOracle(t *testing.T) {
	t.Helper()
	skipIfDockerMissing(t)
	ctx, cancel := contextWithTimeout(10 * time.Minute)
	defer cancel()
	if err := ensureOracleImage(ctx); err != nil {
		t.Fatal(err)
	}
}

// resolveTarget 从环境变量解析对照目标并在非法值时终止测试。
func resolveTarget(t *testing.T) (Target, error) {
	t.Helper()
	target, err := TargetFromEnv()
	if err != nil {
		return TargetGo, err
	}
	return target, nil
}

// launchWithPorts 合并配置并启动服务，失败时清理半成品 oracle 容器。
func launchWithPorts(t *testing.T, target Target, moduleRoot, base string, opt StartOptions, p Ports, srv *Server) error {
	t.Helper()
	if opt.AdjacentRTC {
		p.RTCUDP = p.Shell
	}
	merged, overlaysErr := buildMergedConfig(base, opt, p, target)
	if overlaysErr != nil {
		return overlaysErr
	}
	cfgPath := writeTempConfig(t, moduleRoot, merged)
	started, startErr := startServerByTarget(t, target, moduleRoot, p, cfgPath, opt)
	if startErr != nil {
		if o, ok := started.(*oracleServer); ok && len(o.cid) > 0 {
			if rmErr := dockerRemove(o.cid); rmErr != nil {
				startErr = errors.Join(startErr, rmErr)
			}
		}
		return startErr
	}
	*srv = started
	return nil
}

// startServerByTarget 按目标和环境需求选择启动方式，容器启动失败时交给上层清理。
// 允许超长：保留原有启动参数，让两种服务使用同一份端口与配置。
func startServerByTarget(t *testing.T, target Target, moduleRoot string, p Ports, cfgPath string, opt StartOptions) (Server, error) {
	threads := opt.threadsOrDefault()
	if target == TargetOracle || opt.LinuxFFmpeg {
		return startImageServer(t, p, cfgPath, threads, target)
	}
	return startGoServer(t, moduleRoot, p, cfgPath, threads)
}

// buildMergedConfig 生成合并后的 config.ini 文本。
func buildMergedConfig(base string, opt StartOptions, p Ports, target Target) (string, error) {
	overlays, err := buildOverlays(base, opt, p, target)
	if err != nil {
		return "", err
	}
	return ApplyConfigOverlays(base, overlays)
}

// 允许超长：Shell、RTMPS、RTSPS 和信令共用一个映射端口，集中核对互斥条件和覆盖顺序。
// buildOverlays 组装端口、Shell 端口（按需）、额外覆盖与 Hook 回调地址。
func buildOverlays(base string, opt StartOptions, p Ports, target Target) ([]ConfigOverlay, error) {
	overlays := DefaultPortOverlays(p)
	// 旧金样按官方 2048 包录制；两个引擎都显式使用相同窗口，用例仍可另行覆盖。
	overlays = append(overlays, ConfigOverlay{Section: "rtc", Key: "maxRtpCacheSize", Value: "2048"})
	if opt.EnableTURN {
		overlays = append(overlays, ConfigOverlay{Section: "rtc", Key: "port", Value: "0"}, ConfigOverlay{Section: "rtc", Key: "tcpPort", Value: "0"},
			ConfigOverlay{Section: "rtc", Key: "icePort", Value: strconv.Itoa(p.RTCUDP)}, ConfigOverlay{Section: "rtc", Key: "iceTcpPort", Value: strconv.Itoa(p.RTCTCP)})
	}
	if opt.EnableRTSPS {
		if opt.EnableShell || opt.EnableRTMPS || opt.EnableSignaling {
			return nil, errors.New("RTSPS 不能和 Shell、RTMPS 或信令共用端口")
		}
		overlays = append(overlays, ConfigOverlay{Section: "rtsp", Key: "sslport", Value: strconv.Itoa(p.Shell)})
	}
	if opt.EnableSignaling {
		if opt.EnableShell || opt.EnableRTMPS {
			return nil, errors.New("信令测试不能和 Shell、RTMPS 共用端口")
		}
		key := "signalingPort"
		if opt.SignalingTLS {
			key = "signalingSslPort"
		}
		overlays = append(overlays, ConfigOverlay{Section: "rtc", Key: key, Value: strconv.Itoa(p.Shell)})
	}
	if opt.EnableRTMPS {
		if opt.EnableShell {
			return nil, errors.New("RTMPS 和 Shell 测试不能共用同一个监听端口")
		}
		overlays = append(overlays, ConfigOverlay{Section: "rtmp", Key: "sslport", Value: strconv.Itoa(p.Shell)})
	}
	if opt.EnableShell {
		overlays = append(overlays, ConfigOverlay{Section: "shell", Key: "port", Value: fmt.Sprintf("%d", p.Shell)})
	}
	overlays = append(overlays, opt.ExtraOverlays...)
	if opt.Hook == nil {
		return overlays, nil
	}
	names := resolveHookNames(base, opt.HookNames)
	hookBase := hookBaseURL(target, opt.Hook.Port())
	hookOverlays, err := HookOverlays(hookBase, names)
	if err != nil {
		return nil, err
	}
	return append(overlays, hookOverlays...), nil
}

// resolveHookNames 解析 Hook 名称列表，支持 "*" 展开底稿全部 on_ 键。
func resolveHookNames(base string, names []string) []string {
	if len(names) == 0 {
		return []string{"on_server_started"}
	}
	var out []string
	for _, n := range names {
		if n == "*" {
			out = append(out, HookKeysFromConfig(base)...)
			continue
		}
		out = append(out, n)
	}
	return out
}

// hookBaseURL 按目标生成容器内可访问的 Hook 根 URL。
func hookBaseURL(target Target, port int) string {
	if target == TargetOracle {
		return fmt.Sprintf("http://host.docker.internal:%d/index/hook", port)
	}
	return fmt.Sprintf("http://127.0.0.1:%d/index/hook", port)
}

// registerServerCleanup 注册关闭与失败时日志输出；后进先出保证失败时先打日志再 Close。
func registerServerCleanup(t *testing.T, srv Server) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := contextWithTimeout(15 * time.Second)
		defer cancel()
		if cerr := srv.Close(ctx); cerr != nil {
			t.Logf("关闭 MediaServer: %v", cerr)
		}
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("MediaServer 日志:\n%s", srv.Logs())
		}
	})
}
