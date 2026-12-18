package version

import (
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
)

// TestServerName 服务标识与官方版 -v 输出和默认 404 页里的写法逐字相同。
func TestServerName(t *testing.T) {
	const want = "ZLMediaKit(git hash:874c96f/2026-12-16T11:25:49+08:00,branch:master,build time:2026-12-16T12:43:58)"
	if got := ServerName(); got != want {
		t.Errorf("ServerName() = %q，期望 %q", got, want)
	}
	notFound := config.New().Snapshot().Get("http.notFound")
	if !strings.Contains(notFound, "<center>"+want+"</center>") {
		t.Errorf("默认 404 页里的服务标识和 ServerName 不一致: %q", notFound)
	}
}
