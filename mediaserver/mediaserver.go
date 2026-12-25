// Package mediaserver 让宿主在自己的进程里运行 Go-ZLM，不经过命令行或子进程。
package mediaserver

import (
	"context"
	"errors"

	"github.com/gowvp/go-zlmediakit/internal/app"
)

// Options 使用独立 INI 配置，避免改写独立 MediaServer 的配置文件。
type Options struct {
	ConfigPath string
	SSLPath    string
	AssetDir   string
}

// Server 持有实际管理地址和生命周期，媒体端口仍来自 INI。
// Secret 仅供宿主调用管理 API，不应写入日志或发给浏览器。
type Server struct {
	APIAddr        string
	Secret         string
	MediaHTTPPort  int
	MediaHTTPSPort int
	cancel         context.CancelFunc
	done           chan struct{}
	err            error
}

// Start 绑定全部监听后才返回；遇到错误会等待已取得的资源释放。
func Start(parent context.Context, options Options) (*Server, error) {
	if err := parent.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	server := &Server{cancel: cancel, done: make(chan struct{})}
	ready := make(chan struct{})
	go func() {
		defer close(server.done)
		server.err = app.Run(ctx, app.EmbeddedRuntime{
			ConfigPath: options.ConfigPath, SSLPath: options.SSLPath, AssetDir: options.AssetDir,
			Ready: func(info app.EmbeddedReady) {
				server.APIAddr, server.Secret = info.APIAddr, info.Secret
				server.MediaHTTPPort, server.MediaHTTPSPort = info.MediaHTTPPort, info.MediaHTTPSPort
				close(ready)
			},
		})
	}()
	select {
	case <-ready:
		if err := parent.Err(); err != nil {
			server.Close() // 尽力清理：父上下文已取消，不返回刚就绪的服务
			return nil, err
		}
		return server, nil
	case <-server.done:
		cancel()
		if server.err == nil {
			return nil, errors.New("Go-ZLM 未就绪即退出")
		}
		return nil, server.err
	case <-parent.Done():
		server.Close() // 尽力清理：取消启动并等待回收监听
		return nil, parent.Err()
	}
}

// Close 中止服务并等待监听与媒体资源释放；允许重复调用。
func (s *Server) Close() error {
	s.cancel()
	return s.Wait()
}

// Wait 不改变服务状态，只等待退出并返回服务退出原因。
func (s *Server) Wait() error {
	<-s.done
	return s.err
}
