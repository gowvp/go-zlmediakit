package rtpsender

import "testing"

// TestCloseDelayDefault 未指定时使用默认被动等待毫秒数。
func TestCloseDelayDefault(t *testing.T) {
	var empty Args
	if empty.closeDelay() != defaultCloseDelayMs {
		t.Fatal("默认应 5000ms")
	}
	a := Args{CloseDelayMs: 100}
	if a.closeDelay() != 100 {
		t.Fatal("应尊重配置")
	}
}
