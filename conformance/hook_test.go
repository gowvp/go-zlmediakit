package conformance

import (
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestHook_serverStarted 等待并比对 on_server_started 完整 Hook 请求。
func TestHook_serverStarted(t *testing.T) {
	harness.PendingGo(t, "ZLM-56", "实现 on_server_started Hook 后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{Start: harness.StartOptions{HookNames: []string{"on_server_started"}}})
	c.HookWait("/index/hook/on_server_started", 1, 30*time.Second, hookServerStartedRules()...)
	if c.Server() == nil {
		t.Fatal("Server 不应为空")
	}
}
