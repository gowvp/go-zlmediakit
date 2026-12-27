package rtpserver

import (
	"path/filepath"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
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

// TestEnvConcurrentFactory 模拟五路 GB 首包同时到达，检查共享工厂只会建一次且不会替换外部传入的工厂。
func TestEnvConcurrentFactory(t *testing.T) {
	const streams = 5 // 和业务混压中的收流路数一致。
	for _, provided := range []*media.Factory{nil, media.NewFactory()} {
		env := &Env{Factory: provided}
		start := make(chan struct{})
		got := make(chan *media.Factory, streams)
		for range streams {
			go func() {
				<-start
				got <- env.factory()
			}()
		}
		close(start)
		want := provided
		for range streams {
			f := <-got
			if want == nil {
				want = f
			}
			if f == nil || f != want {
				t.Errorf("五路首包未共用工厂，实际 %p，期望 %p", f, want)
			}
		}
		if env.Factory != want {
			t.Error("收流环境没有保留共享工厂")
		}
	}
}
