package rtpserver

import (
	"path/filepath"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
)

// TestEnv_MuxerConfigGopCache 测试 RTP 服务的环境配置读取 rtp_proxy.gop_cache 行为。
func TestEnv_MuxerConfigGopCache(t *testing.T) {
	cfg := config.New()
	env := &Env{Config: cfg}

	// 1. 默认值断言
	mc := env.muxerConfig()
	if mc.GopCache != 1 {
		t.Fatalf("默认 rtp_proxy.gop_cache 期望为 1，实际为 %d", mc.GopCache)
	}

	// 2. 自定义配置断言（通过 Update 修改）
	p := filepath.Join(t.TempDir(), "config.ini")
	if _, err := cfg.Update(map[string]string{"rtp_proxy.gop_cache": "4"}, nil, p); err != nil {
		t.Fatalf("Update rtp_proxy.gop_cache 失败: %v", err)
	}
	mc = env.muxerConfig()
	if mc.GopCache != 4 {
		t.Fatalf("设置 rtp_proxy.gop_cache=4 期望生效为 4，实际为 %d", mc.GopCache)
	}
}
