// 本示例在宿主进程里启动 Go-ZLM，等待 Ctrl+C 后同步关闭服务。
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/gowvp/go-zlmediakit/mediaserver"
)

// main 展示宿主保留自己的信号和日志管理，只把媒体生命周期交给 mediaserver。
func main() {
	if err := serve(); err != nil {
		slog.Error("Go-ZLM 示例退出", "err", err)
		os.Exit(1)
	}
}

// serve 让启动失败返回非零退出码，同时让关闭路径执行完 defer。
func serve() error {
	ini := flag.String("config", "", "独立的 Go-ZLM INI 路径")
	assets := flag.String("assets", ".", "媒体文件与资源的基准目录")
	ssl := flag.String("ssl", "", "可选 TLS 证书或证书目录")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv, err := mediaserver.Start(ctx, mediaserver.Options{ConfigPath: *ini, AssetDir: *assets, SSLPath: *ssl})
	if err != nil {
		return err
	}
	slog.Info("Go-ZLM 已启动", "api_addr", srv.APIAddr, "media_http_port", srv.MediaHTTPPort)
	return srv.Wait()
}
