package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestPendingGoReport 按卡片分组列出 PendingGo 剩余位置。
func TestPendingGoReport(t *testing.T) {
	root := harness.ModuleRoot(t)
	calls, bad, err := harness.ListPendingGoCalls(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bad {
		t.Logf("格式错误: %s", b)
	}
	t.Logf("PendingGo 剩余 %d 处", len(calls))
	last := ""
	for _, c := range calls {
		if c.Card != last {
			t.Logf("--- %s ---", c.Card)
			last = c.Card
		}
		t.Logf("%s:%d: %s", c.File, c.Line, c.RemoveWhen)
	}
}

// TestPendingGoMarkers 发现格式错误的 PendingGo 调用时失败。
func TestPendingGoMarkers(t *testing.T) {
	root := harness.ModuleRoot(t)
	_, bad, err := harness.ListPendingGoCalls(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Fatalf("PendingGo 格式错误 %d 处: %v", len(bad), bad)
	}
}
