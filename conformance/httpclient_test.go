package conformance

import (
	"fmt"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// hookStartedPath 是被改成跳转的 Hook 路径。
	hookStartedPath = "/index/hook/on_server_started"
	// hookRedirectedPath 是跳转目标路径，只有官方版真的跟随了跳转才会收到请求。
	hookRedirectedPath = "/index/hook/redirected"
	// hookWaitTimeout 是等待一次 Hook 请求的最长时间：官方版启动后约 5 秒才发 on_server_started。
	hookWaitTimeout = 40 * time.Second
	// hookQuietPeriod 是确认「不会再来请求」要观察的时间，要盖住官方版 Hook 重试的延迟（3 秒）。
	hookQuietPeriod = 8 * time.Second
)

// redirectRules 只约束跳转后那条请求：Host 必须是 Hook 接收器的地址。
func redirectRules() []harness.Rule {
	return []harness.Rule{
		{In: harness.InHeader("Host"), Equals: "{{hook.host}}", Reason: "容器访问宿主 Hook 的主机名与端口"},
	}
}

// redirectHook 启动 Hook 接收器，并把 on_server_started 的应答设成给定状态码的跳转。
func redirectHook(t *testing.T, status int) *harness.HookServer {
	t.Helper()
	hs := harness.StartHookServer(t)
	hs.SetHandler(hookStartedPath, harness.HookHandler{
		StatusCode: status,
		Headers: []harness.Header{
			{Name: "Location", Value: "/index/hook/redirected"},
			{Name: "Content-Length", Value: "0"},
		},
	})
	return hs
}

// startRedirectCase 用给定的 Hook 接收器启动服务，只开 on_server_started。
func startRedirectCase(t *testing.T, hs *harness.HookServer) *harness.Case {
	t.Helper()
	return harness.NewCase(t, harness.CaseOptions{Start: harness.StartOptions{Hook: hs, HookNames: []string{"on_server_started"}}})
}

// TestHTTPClient_followRedirect 比对 HTTP 客户端遇到 301、302、303、307 时是否跟随：
// 跟随时第二次请求发到 Location 指向的路径，方法不变，头集合与第一次一致。
func TestHTTPClient_followRedirect(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307} {
		t.Run(fmt.Sprintf("s%d", status), func(t *testing.T) {
			harness.PendingGo(t, "ZLM-56", "实现 Hook 客户端后删除本行")
			c := startRedirectCase(t, redirectHook(t, status))
			c.HookWait(hookStartedPath, 1, hookWaitTimeout, hookServerStartedRules()...)
			c.HookWait(hookRedirectedPath, 1, hookWaitTimeout, redirectRules()...)
		})
	}
}

// TestHTTPClient_noFollowOtherStatus 比对 HTTP 客户端遇到 300、304、308 时不跟随跳转：跳转目标在观察期内收不到请求。
func TestHTTPClient_noFollowOtherStatus(t *testing.T) {
	for _, status := range []int{300, 304, 308} {
		t.Run(fmt.Sprintf("s%d", status), func(t *testing.T) {
			harness.PendingGo(t, "ZLM-56", "实现 Hook 客户端后删除本行")
			hs := redirectHook(t, status)
			c := startRedirectCase(t, hs)
			c.HookWait(hookStartedPath, 1, hookWaitTimeout, hookServerStartedRules()...)
			// 否定断言：在观察期内等跳转目标，等不到（超时）才对。
			if _, err := hs.WaitFor(hookRedirectedPath, 1, hookQuietPeriod); err == nil {
				t.Fatalf("状态 %d 不应该被跟随，但收到了 %s 的请求", status, hookRedirectedPath)
			}
		})
	}
}
