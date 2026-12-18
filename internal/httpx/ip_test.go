package httpx

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
)

// TestIPAllowed IP 白名单：空表和全错的表不限制；单个 IP、区间、IPv6、写错的项。
func TestIPAllowed(t *testing.T) {
	cases := []struct {
		ip, ranges string
		want       bool
	}{
		{"1.2.3.4", "", true},
		{"1.2.3.4", "bad,also-bad", true},
		{"1.2.3.4", "1.2.3.4", true},
		{"1.2.3.5", "1.2.3.4", false},
		{"1.2.3.5", "1.2.3.1-1.2.3.9", true},
		{"::1", "1.2.3.1-1.2.3.9", false},
		{"::1", "::1", true},
		{"1.2.3.5", "bad, 1.2.3.1-1.2.3.9", true},
		{"::ffff:1.2.3.5", "1.2.3.1-1.2.3.9", true},
		{"not-an-ip", "1.2.3.4", false},
		{"not-an-ip", "", true},
		{"1.2.3.5", "1.2.3.9-1.2.3.1", false},
		{"1.2.3.5", "1.2.3.1-::1", true}, // 两端地址族不同，这一项作废，没有有效项就不限制
	}
	for _, c := range cases {
		if got := IPAllowed(ParseIP(c.ip), c.ranges); got != c.want {
			t.Errorf("IPAllowed(%s, %q) = %v", c.ip, c.ranges, got)
		}
	}
}

// newIPServer 按 ini 文字创建服务核心。
func newIPServer(t *testing.T, ini string) *Server {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.ini")
	if err := os.WriteFile(path, []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.New()
	if _, err := cfg.Load(path); err != nil {
		t.Fatal(err)
	}
	return New(cfg)
}

// TestPeerIPForwarded 转发头为空时取连接地址；配置了转发头且请求带了就原样取它；转发头里写了非 IP 的东西，白名单判断按无效地址处理。
func TestPeerIPForwarded(t *testing.T) {
	r := &http.Request{RemoteAddr: "[::ffff:10.1.2.3]:5555", Header: http.Header{}}
	s := newIPServer(t, "[http]\nforwarded_ip_header=X-Real-IP\nallow_ip_range=10.0.0.0-10.255.255.255\n")
	if got := s.PeerIP(r); got != "10.1.2.3" {
		t.Errorf("无转发头: %q", got)
	}
	if got := PeerPort(r); got != 5555 {
		t.Errorf("端口: %d", got)
	}
	if !s.ClientAllowed(r) {
		t.Error("10.1.2.3 应当放行")
	}
	r.Header.Set("X-Real-IP", "8.8.8.8")
	if got := s.PeerIP(r); got != "8.8.8.8" || s.ClientAllowed(r) {
		t.Errorf("转发头 8.8.8.8: %q 放行=%v", got, s.ClientAllowed(r))
	}
	r.Header.Set("X-Real-IP", "1.1.1.1, 2.2.2.2")
	if s.ClientAllowed(r) {
		t.Error("转发头不是单个 IP 时应当拒绝")
	}
	if PeerPort(&http.Request{RemoteAddr: "bad"}) != 0 || PeerPort(&http.Request{RemoteAddr: "1.2.3.4:x"}) != 0 {
		t.Error("坏端口应返回 0")
	}
}

// TestConnAllowedIgnoresForwarded 连接地址的白名单判断完全不看转发头：头里写范围内的地址放不开范围外的连接，
// 头里写范围外的地址也拦不住范围内的连接；ConnIP 只返回连接地址（IPv4 映射的 IPv6 还原成 IPv4）。
func TestConnAllowedIgnoresForwarded(t *testing.T) {
	s := newIPServer(t, "[http]\nforwarded_ip_header=X-Real-IP\nallow_ip_range=10.0.0.0-10.255.255.255\n")
	in := &http.Request{RemoteAddr: "[::ffff:10.1.2.3]:5555", Header: http.Header{"X-Real-Ip": {"8.8.8.8"}}}
	out := &http.Request{RemoteAddr: "8.8.4.4:5555", Header: http.Header{"X-Real-Ip": {"10.1.2.3"}}}
	if !s.ConnAllowed(in) || s.ClientAllowed(in) {
		t.Errorf("范围内的连接: ConnAllowed=%v（应放行） ClientAllowed=%v（按转发头应拦）", s.ConnAllowed(in), s.ClientAllowed(in))
	}
	if s.ConnAllowed(out) || !s.ClientAllowed(out) {
		t.Errorf("范围外的连接: ConnAllowed=%v（应拦） ClientAllowed=%v（按转发头应放行）", s.ConnAllowed(out), s.ClientAllowed(out))
	}
	if got := ConnIP(in); got != "10.1.2.3" {
		t.Errorf("ConnIP = %q", got)
	}
	if got := ConnIP(&http.Request{RemoteAddr: "bad"}); got != "bad" {
		t.Errorf("取不出端口时原样返回: %q", got)
	}
}
