package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/gowvp/go-zlmediakit/internal/cli"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/tlsconf"
)

// EmbeddedRuntime 保存宿主管理的入口参数；不安装信号处理、不改全局日志。
type EmbeddedRuntime struct {
	ConfigPath string
	SSLPath    string
	AssetDir   string
	Ready      func(EmbeddedReady)
}

// EmbeddedReady 报告已绑定的管理地址和对外 HTTP 媒体端口。
type EmbeddedReady struct {
	APIAddr        string
	Secret         string
	MediaHTTPPort  int
	MediaHTTPSPort int
}

// Run 在同一进程执行媒体服务，直到宿主取消或启动失败。
func Run(parent context.Context, runtimeConfig EmbeddedRuntime) error {
	if runtimeConfig.ConfigPath == "" || runtimeConfig.Ready == nil {
		return fmt.Errorf("Go-ZLM 缺少配置路径或就绪回调")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if runtimeConfig.AssetDir != "" {
		exe = filepath.Join(runtimeConfig.AssetDir, filepath.Base(exe))
	}
	cfg := config.New()
	if _, err := cfg.Load(runtimeConfig.ConfigPath); err != nil {
		return err
	}
	if _, err := cfg.EnsureSecret(runtimeConfig.ConfigPath); err != nil {
		return err
	}
	store := tlsconf.NewStore()
	if runtimeConfig.SSLPath != "" {
		if _, err := store.LoadPath(runtimeConfig.SSLPath); err != nil {
			return err
		}
	}
	ctx, stop := context.WithCancel(parent)
	defer stop()
	opts := cli.Options{Config: runtimeConfig.ConfigPath, SSL: runtimeConfig.SSLPath, Threads: runtime.NumCPU()}
	return runService(ctx, stop, opts, exe, cfg, store, &runtimeConfig)
}
