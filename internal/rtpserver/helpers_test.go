package rtpserver

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

// 测试里统一的等待上限：事件到了立刻返回，只有失败时才会等满。
const waitLimit = 10 * time.Second

// fakeHooks 是可编程的 Hook：可以拒绝、延迟鉴权，记录所有回调。
type fakeHooks struct {
	mu          sync.Mutex
	rejectWith  string
	delay       chan struct{} // 非 nil 时 Publish 要等它关闭
	publishes   []media.MediaInfo
	timeouts    []timeoutEvent
	noneReaders int
	flows       []uint64
	flowOver    bool
	closeOnNone bool
}

// timeoutEvent 是记录下来的 on_rtp_server_timeout 参数。
type timeoutEvent struct {
	port    uint16
	tuple   media.MediaTuple
	tcpMode int
	reuse   bool
	ssrc    uint32
}

// Publish 记录调用，按设置延迟或拒绝。
func (h *fakeHooks) Publish(_ context.Context, info media.MediaInfo, _ media.OriginType, _ hook.Session) (media.ProtocolOption, error) {
	h.mu.Lock()
	h.publishes = append(h.publishes, info)
	delay, reject := h.delay, h.rejectWith
	h.mu.Unlock()
	if delay != nil {
		<-delay
	}
	if reject != "" {
		return media.ProtocolOption{}, &hookErr{reject}
	}
	return media.NewProtocolOption(config.New().Snapshot()), nil
}

// hookErr 是鉴权拒绝时的错误。
type hookErr struct{ msg string }

// Error 返回拒绝原因。
func (e *hookErr) Error() string { return e.msg }

// StreamNoneReader 记录无人观看回调。
func (h *fakeHooks) StreamNoneReader(context.Context, *media.Source, bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.noneReaders++
	return h.closeOnNone
}

// FlowThresholdReached 由 flowOver 决定。
func (h *fakeHooks) FlowThresholdReached(uint64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.flowOver
}

// FlowReport 记录流量上报。
func (h *fakeHooks) FlowReport(_ context.Context, _ media.MediaInfo, _ hook.Session, total, _ uint64, _ bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.flows = append(h.flows, total)
}

// SendRtpStopped 满足 Hooks 接口；测试里不记录。
func (h *fakeHooks) SendRtpStopped(context.Context, media.MediaTuple, string, media.OriginType, string, string, int) {
}

// RtpServerTimeout 记录超时回调。
func (h *fakeHooks) RtpServerTimeout(_ context.Context, port uint16, t media.MediaTuple, mode int, reuse bool, ssrc uint32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.timeouts = append(h.timeouts, timeoutEvent{port, t, mode, reuse, ssrc})
}

// newTestEnv 创建测试用的环境：默认配置、真实的流注册表、可选的假 Hook。
func newTestEnv(t *testing.T, h *fakeHooks, kv map[string]string) *Env {
	t.Helper()
	cfg := config.New()
	if _, err := cfg.Update(kv, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
		t.Fatal(err)
	}
	reg := media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfigFrom(cfg.Snapshot()) })
	reg.Traffic.Enable()
	env := &Env{Config: cfg, Registry: reg, CheckInterval: 20 * time.Millisecond}
	if h != nil {
		env.Hooks = h
	}
	return env
}

// h264Units 读取测试素材并切成接入单元。
func h264Units(t *testing.T) [][]byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "media", "h264_320x240_15.h264"))
	if err != nil {
		t.Fatal(err)
	}
	units := rtptest.H264AccessUnits(data)
	if len(units) < 10 {
		t.Fatalf("素材接入单元太少：%d", len(units))
	}
	return units
}

// psPackets 生成 PS 的 RTP 包。
func psPackets(t *testing.T, ssrc uint32, n int) [][]byte {
	t.Helper()
	pk, err := rtptest.PSRTP(h264Units(t)[:n], rtptest.Options{SSRC: ssrc, FPS: 15})
	if err != nil {
		t.Fatal(err)
	}
	return pk
}

// eventually 轮询条件直到成立或超时，不用固定 sleep。
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待超时：%s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// testSock 是测试里用的连接信息。
var testSock = media.SockInfo{PeerIP: "10.0.0.2", PeerPort: 5060, LocalIP: "10.0.0.1", LocalPort: 10000, Identifier: "s"}
