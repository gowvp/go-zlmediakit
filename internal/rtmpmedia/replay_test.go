package rtmpmedia

import (
	"net"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestReplayBridgeGoldens 用官方版录下的桥接金样和同名推流争用金样回放进程内的 RTMP 服务（Registry 作媒体源），
// 与同一份 conformance 黑盒金样比对，作为 Go 版桥接和登记冲突行为的证据。
// 各用例组各启一个本机随机端口的服务、互不依赖，所以子测试并行跑；环境变量只在父测试里设，并行的子测试只读。
func TestReplayBridgeGoldens(t *testing.T) {
	t.Setenv("ZLM_TARGET", "go")
	for _, g := range slices.Concat(scenarios.BridgeGroups(), scenarios.PublishRaceGroups()) {
		t.Run(g.Name, func(t *testing.T) {
			t.Parallel()
			replayBridgeGroup(t, g)
		})
	}
}

// replayBridgeGroup 按用例组配置启动 RTMP 服务并回放桥接脚本。
func replayBridgeGroup(t *testing.T, g scenarios.RTMPGroup) {
	t.Helper()
	mediaCfg, rtmpCfg := configFromOverlays(t, g.Start.ExtraOverlays)
	reg := NewRegistry(mediaCfg)
	port := startBridgeRTMP(t, rtmp.NewServer(rtmpCfg, reg))
	scenarios.ReplayRTMP(t, g, harness.NewInProcessServerWithPorts(harness.Ports{RTMP: port}, ""), nil)
}

// configFromOverlays 把桥接用例组的配置覆盖翻译成 rtmpmedia.Config 与 rtmp.Config。
func configFromOverlays(t *testing.T, overlays []harness.ConfigOverlay) (Config, rtmp.Config) {
	t.Helper()
	rtmpCfg := rtmp.DefaultConfig()
	mediaCfg := Config{
		Sink:           ConfigFrom(config.New().Snapshot()).Sink,
		DirectProxy:    true,
		Enhanced:       true,
		ContinuePushMS: 15000,
		MaxStreamWait:  15 * time.Second,
	}
	for _, o := range overlays {
		switch o.Section + "." + o.Key {
		case "general.maxStreamWaitMS":
			n, err := strconv.Atoi(o.Value)
			if err != nil {
				t.Fatalf("配置覆盖 %s.%s 的值 %q 不是整数", o.Section, o.Key, o.Value)
			}
			mediaCfg.MaxStreamWait = time.Duration(n) * time.Millisecond
		case "rtmp.directProxy":
			mediaCfg.DirectProxy = o.Value == "1"
		case "rtmp.enhanced":
			mediaCfg.Enhanced = o.Value == "1"
		case "rtmp.handshakeSecond":
			n, err := strconv.Atoi(o.Value)
			if err != nil {
				t.Fatalf("配置覆盖 %s.%s 的值 %q 不是整数", o.Section, o.Key, o.Value)
			}
			rtmpCfg.HandshakeSeconds = n
		case "rtmp.keepAliveSecond":
			n, err := strconv.Atoi(o.Value)
			if err != nil {
				t.Fatalf("配置覆盖 %s.%s 的值 %q 不是整数", o.Section, o.Key, o.Value)
			}
			rtmpCfg.KeepAliveSeconds = n
		default:
			t.Fatalf("桥接回放不认识的配置覆盖 %s.%s", o.Section, o.Key)
		}
	}
	return mediaCfg, rtmpCfg
}

// startBridgeRTMP 在本机随机端口启动 RTMP 服务，测试结束自动关闭。
func startBridgeRTMP(t *testing.T, srv *rtmp.Server) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	reg := netx.NewRegistry()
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
