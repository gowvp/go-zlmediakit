package conformance

import (
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestWHIPTimeout 使用错误 token 轮询，既能确认会话存活，又不会提前结束被测会话。
func TestWHIPTimeout(t *testing.T) {
	h := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "未连接的推流超时回收", Start: harness.StartOptions{
		Hook: h, HookNames: []string{"on_publish", "on_stream_changed"},
		ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "timeoutSec", "1")},
	}})
	status, body, loc := whipRequest(t, c.Server().HTTPBaseURL()+whipURL+"timeout", whipOffer(t))
	if status != 201 {
		t.Fatal(status, body)
	}
	deadline := time.Now().Add(rtcDeadline)
	for {
		code, msg, location := whipRequest(t, loc+"bad", "")
		if location != "" {
			t.Fatal("删除时不应返回新的会话地址")
		}
		if code == 404 {
			whipDoc(c, "expired", []any{code, msg})
			break
		}
		if code != 401 || time.Now().After(deadline) {
			t.Fatal(code, msg)
		}
		time.Sleep(hlsPollInterval) // 轮询间隔，直到错误 token 不再命中会话
	}
	hlsMustRecords(t, h, whipPublish, 1)
	hlsMustRecords(t, h, whipChanged, 0)
}
