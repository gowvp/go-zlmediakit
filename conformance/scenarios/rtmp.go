package scenarios

import (
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// RTMPGroup 是一组共用同一台被测服务的 RTMP 对照用例：Name 同时是金样文件名和黑盒测试函数名，
// 组里每个具体用例是一条 doc 观测（名字形如 HS/simple），差异报告能直接指出是哪个用例不同。
// Hooks 非空时，这组用例会先启动一个 Hook 接收器，并把列出的 Hook 指到它上面。
type RTMPGroup struct {
	Name    string
	Start   harness.StartOptions
	Hooks   []string
	Mutates string
	Run     func(c *harness.Case, hook *harness.HookServer)
}

// plain 把“返回用例列表的函数”包成不需要 Hook 接收器的用例组运行函数，rules 是整组共用的规范化规则。
func plain(cases func() []rtmpCase, rules ...harness.Rule) func(*harness.Case, *harness.HookServer) {
	return func(c *harness.Case, _ *harness.HookServer) { runCases(c, cases(), rules...) }
}

// RTMPGroups 返回全部 RTMP 用例组，顺序固定。
func RTMPGroups() []RTMPGroup {
	return []RTMPGroup{
		{Name: "TestRTMP_handshake", Run: plain(handshakeCases)},
		{Name: "TestRTMP_chunk", Run: plain(chunkCases)},
		{Name: "TestRTMP_control", Run: plain(controlCases)},
		{Name: "TestRTMP_amf", Run: plain(amfCases)},
		{
			Name:  "TestRTMP_session",
			Start: harness.StartOptions{ExtraOverlays: overlays("general", "maxStreamWaitMS", strconv.Itoa(cmdStreamWait))},
			Run:   plain(func() []rtmpCase { return append(commandCases(), streamCases()...) }, maskServerName()),
		},
		{
			Name:  "TestRTMP_timeout",
			Start: harness.StartOptions{ExtraOverlays: overlays("rtmp", "handshakeSecond", strconv.Itoa(timeoutSec), "rtmp", "keepAliveSecond", strconv.Itoa(timeoutSec))},
			Run:   plain(timeoutCases, maskServerName()),
		},
		{Name: "TestRTMP_concurrent", Run: plain(concurrentCases)},
		{
			Name: "TestRTMP_auth",
			Start: harness.StartOptions{ExtraOverlays: overlays(
				"general", "maxStreamWaitMS", strconv.Itoa(cmdStreamWait),
				"hook", "timeoutSec", strconv.Itoa(hookTimeoutSec),
				"hook", "retry", "0",
			)},
			Hooks: []string{"on_publish", "on_play"},
			Run: func(c *harness.Case, h *harness.HookServer) {
				runCases(c, authCases(h), maskServerName())
			},
		},
	}
}

// RTMPNames 返回全部 RTMP 用例组的名字。
func RTMPNames() []string {
	var out []string
	for _, g := range RTMPGroups() {
		out = append(out, g.Name)
	}
	return out
}

// FindRTMP 按名字找 RTMP 用例组：协议层、桥接、找不到流和同名推流争用的用例组都能找到。
func FindRTMP(name string) (RTMPGroup, bool) {
	for _, g := range slices.Concat(RTMPGroups(), BridgeGroups(), NotFoundGroups(), PublishRaceGroups()) {
		if g.Name == name {
			return g, true
		}
	}
	return RTMPGroup{}, false
}

// RunRTMP 按名字取出用例组，对测试台按 ZLM_TARGET 选定的服务运行；名字不存在直接失败。
func RunRTMP(t *testing.T, name string) {
	t.Helper()
	g, ok := FindRTMP(name)
	if !ok {
		t.Fatalf("没有名为 %q 的 RTMP 用例组", name)
	}
	// 每组单独启动服务与 Hook，组内连接仍按金样顺序执行。大量连接和同名推流争用单独跑，避免互相抢占资源。
	if name != "TestRTMP_concurrent" && name != "TestRTMP_publishRace" {
		harness.ParallelGo(t)
	}
	opts := harness.CaseOptions{Name: name, Start: g.Start, Mutates: g.Mutates}
	var hook *harness.HookServer
	if len(g.Hooks) > 0 {
		hook = harness.StartHookServer(t)
		opts.Start.Hook = hook
		opts.Start.HookNames = g.Hooks
	}
	g.Run(harness.NewCase(t, opts), hook)
}

// ReplayRTMP 用测试进程里已经启动的服务回放一组 RTMP 用例：只和官方版录下的金样比对，不录制。
// 用例组需要 Hook 接收器时由调用方创建并传入，服务端要把鉴权请求发到它上面。
func ReplayRTMP(t *testing.T, g RTMPGroup, srv harness.Server, hook *harness.HookServer) {
	t.Helper()
	g.Run(harness.NewCaseWithServer(t, harness.CaseOptions{Name: g.Name}, srv), hook)
}

// rtmpCase 是一个具名的 RTMP 会话用例：run 拿到连接工厂，返回要记进金样的文档。
type rtmpCase struct {
	name string
	run  func(e *rtmpwire.Env) (any, error)
}

// runCases 把一组用例依次登记成 doc 观测；每个用例用各自的连接，互不影响。
func runCases(c *harness.Case, cases []rtmpCase, rules ...harness.Rule) {
	for _, rc := range cases {
		c.Doc(rc.name, func(srv harness.Server) (any, error) {
			e := &rtmpwire.Env{Addr: harness.ServerAddr(srv, srv.Ports().RTMP)}
			defer e.Close()
			return rc.run(e)
		}, rules...)
	}
}

// single 把只用一条连接的用例包成 rtmpCase：fn 里的操作出错时整个用例失败，
// 而不是把错误写进金样。
func single(name string, fn func(s *rtmpwire.Session)) rtmpCase {
	return rtmpCase{name: name, run: func(e *rtmpwire.Env) (any, error) {
		s, err := e.Dial()
		if err != nil {
			return nil, err
		}
		fn(s)
		if err := s.Err(); err != nil {
			return nil, fmt.Errorf("%w", err)
		}
		return s.Result(), nil
	}}
}

// setup 先完成简单握手和 connect，再执行 fn：多数命令、块、控制消息的用例从这里开始。
func setup(name string, fn func(s *rtmpwire.Session)) rtmpCase {
	return single(name, func(s *rtmpwire.Session) {
		s.Setup()
		fn(s)
	})
}

// overlays 把一组“章节、键、值”三元组写成配置覆盖项，参数个数必须是 3 的倍数。
func overlays(triples ...string) []harness.ConfigOverlay {
	var out []harness.ConfigOverlay
	for i := 0; i+2 < len(triples); i += 3 {
		out = append(out, harness.ConfigOverlay{Section: triples[i], Key: triples[i+1], Value: triples[i+2]})
	}
	return out
}

// maskServerName 返回把元数据里 "Streamed by <服务名>" 的服务名换成占位的规则：
// 服务名带版本、分支和编译时间，官方版和 Go 版本来就不同，也不是对外效果的一部分。
func maskServerName() harness.Rule {
	return harness.Rule{
		In:       harness.InBody,
		Regex:    `Streamed by ([^"]*)`,
		Shape:    `.+`,
		Tag:      "server_name",
		Reason:   "元数据 title 里带服务名、版本和编译时间，随构建变化",
		Optional: true,
	}
}
