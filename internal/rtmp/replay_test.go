package rtmp

import (
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// TestReplayOfficialGoldens 用官方版录下的金样回放全部 RTMP 用例组：
// 同一份用例代码在 conformance 里对 MediaServer 跑，这里对进程内的 RTMP 服务跑，会话里的每个字节都必须一致。
func TestReplayOfficialGoldens(t *testing.T) {
	// 鉴权组要启动 Hook 接收器，接收器按 ZLM_TARGET 选监听地址；在这里统一设成 Go 版，各组才能并行（Setenv 不能用在并行的子测试里）。
	t.Setenv("ZLM_TARGET", "go")
	for _, g := range scenarios.RTMPGroups() {
		t.Run(g.Name, func(t *testing.T) {
			t.Parallel()
			replayGroup(t, g)
		})
	}
}

// replayGroup 按用例组声明的配置覆盖启动一个进程内的 RTMP 服务并回放这一组用例。
func replayGroup(t *testing.T, g scenarios.RTMPGroup) {
	t.Helper()
	cfg, maxWait, hookTimeout := applyOverlays(t, g.Start.ExtraOverlays)
	reg := newFakeRegistry(maxWait)
	var hook *harness.HookServer
	if len(g.Hooks) > 0 {
		hook = harness.StartHookServer(t)
		reg.hook = newHookModel(hook.BaseURL(), hookTimeout)
	}
	port := startRTMP(t, NewServer(cfg, reg))
	scenarios.ReplayRTMP(t, g, harness.NewInProcessServerWithPorts(harness.Ports{RTMP: port}, ""), hook)
}

// applyOverlays 把用例组要求的配置覆盖翻译成 RTMP 配置、播放等流的最长时间和 Hook 超时。
func applyOverlays(t *testing.T, overlays []harness.ConfigOverlay) (cfg Config, maxWait, hookTimeout time.Duration) {
	t.Helper()
	cfg = DefaultConfig()
	maxWait, hookTimeout = 15*time.Second, 10*time.Second
	for _, o := range overlays {
		n, err := strconv.Atoi(o.Value)
		if err != nil {
			t.Fatalf("配置覆盖 %s.%s 的值 %q 不是整数", o.Section, o.Key, o.Value)
		}
		switch o.Section + "." + o.Key {
		case "rtmp.handshakeSecond":
			cfg.HandshakeSeconds = n
		case "rtmp.keepAliveSecond":
			cfg.KeepAliveSeconds = n
		case "general.maxStreamWaitMS":
			maxWait = time.Duration(n) * time.Millisecond
		case "hook.timeoutSec":
			hookTimeout = time.Duration(n) * time.Second
		case "hook.retry":
		default:
			t.Fatalf("回放不认识的配置覆盖 %s.%s", o.Section, o.Key)
		}
	}
	return cfg, maxWait, hookTimeout
}

// startRTMP 在本机随机端口启动 RTMP 服务，测试结束自动关闭，返回端口。
func startRTMP(t *testing.T, srv *Server) int {
	t.Helper()
	return serveRTMP(t, srv, netx.NewRegistry())
}

// serveRTMP 用给定的会话登记表在本机随机端口启动 RTMP 服务，返回端口。
// 连接的处理函数全部返回后登记表为空，测试靠它等连接真正结束。
func serveRTMP(t *testing.T, srv *Server, reg *netx.Registry) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcp := netx.NewTCPServer(reg, srv.TCPOptions(), srv.Serve)
	done := make(chan error, 1)
	go func() { done <- tcp.Serve(ln) }()
	t.Cleanup(func() {
		if err := tcp.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		<-done
	})
	return ln.Addr().(*net.TCPAddr).Port
}
