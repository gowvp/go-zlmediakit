package rtpserver

import "testing"

// TestBindHost 能解析成 IP 字面量的原样用，其余退化成 "::"。
func TestBindHost(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1": "127.0.0.1", "0.0.0.0": "0.0.0.0", "::1": "::1", "::": "::",
		"": "::", "中文 a&b": "::", "localhost": "::", "fe80::1%en0": "::",
	} {
		if got := bindHost(in); got != want {
			t.Errorf("bindHost(%q) = %q，期望 %q", in, got, want)
		}
	}
}
