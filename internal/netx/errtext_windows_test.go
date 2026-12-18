//go:build windows

package netx

import (
	"syscall"
	"testing"
)

// TestErrText_WindowsCodes 核对 Windows 的 Winsock 错误码按官方版 get_uv_error 的 Windows 分支归类。
func TestErrText_WindowsCodes(t *testing.T) {
	cases := []struct {
		code syscall.Errno
		want string
	}{
		{10054, "connection reset by peer"},
		{10061, "connection refused"},
		{10048, "address already in use"},
		{10060, "connection timed out"},
		{10035, "resource temporarily unavailable"},
		{10055, "no buffer space available"},
		{10058, "broken pipe"},
		{109, "end of file"},
		{5, "operation not permitted"},
		{10050, "Unknown system error 10050"},
	}
	for _, c := range cases {
		if got := ErrText(c.code); got != c.want {
			t.Errorf("ErrText(%d) = %q, want %q", c.code, got, c.want)
		}
	}
}
