package harness

import (
	"errors"
	"testing"
)

// TestClassifyDockerError 端口冲突文案应映射为 ErrPortUnavailable。
func TestClassifyDockerError(t *testing.T) {
	cases := []string{
		"address already in use",
		"Port is already allocated",
		"ports are not available: udp",
	}
	for _, msg := range cases {
		err := classifyDockerError("start", msg, errors.New("raw"))
		if !errors.Is(err, ErrPortUnavailable) {
			t.Fatalf("msg=%q err=%v", msg, err)
		}
	}
	other := classifyDockerError("start", "network timeout", errors.New("raw"))
	if errors.Is(other, ErrPortUnavailable) {
		t.Fatalf("不应识别为端口占用: %v", other)
	}
}
