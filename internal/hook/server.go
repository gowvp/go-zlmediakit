package hook

import (
	"context"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"log/slog"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// 服务器级回调的地址配置键和保活间隔配置键。
	keyOnServerStarted   = "hook.on_server_started"
	keyOnServerExited    = "hook.on_server_exited"
	keyOnServerKeepalive = "hook.on_server_keepalive"
	keyAliveInterval     = "hook.alive_interval"

	// minAliveInterval 是保活间隔的下限，防止配置成 0 或负数造成忙循环；官方版此时定时器同样没有意义。
	minAliveInterval = 10 * time.Millisecond
)

// ServerStarted 发送 on_server_started：体是整份配置平铺的 JSON（键是「章节.键」，值是字符串，含 api.secret）。
// 总开关关闭或地址为空时什么也不做。同步发送，失败只记日志，由调用方决定是否放到 goroutine 里。
func (c *Client) ServerStarted(ctx context.Context) {
	if !c.Enabled(keyOnServerStarted) {
		return
	}
	snap := c.cfg.Snapshot()
	body := make(map[string]any, len(snap.All()))
	for k, v := range snap.All() {
		body[k] = v
	}
	c.report(ctx, snap.Get(keyOnServerStarted), body)
}

// ServerExited 发送 on_server_exited，体里只有自动附加的字段。总开关关闭或地址为空时什么也不做；
// 进程退出路径上调用，所以是同步的，调用方用带超时的 ctx 控制最长等待。
func (c *Client) ServerExited(ctx context.Context) {
	if !c.Enabled(keyOnServerExited) {
		return
	}
	c.report(ctx, c.cfg.Snapshot().Get(keyOnServerExited), map[string]any{})
}

// StartKeepalive 启动 on_server_keepalive 定时上报，返回停止函数（可重复调用）。
// 和官方版一样，只在启动时检查总开关和地址是否为空，间隔也在此时确定；
// 之后每次到点读取当前的地址，所以热加载配置后新地址立即生效。stats 提供 data 字段的内容（同 getStatistic）。
func (c *Client) StartKeepalive(ctx context.Context, stats func() map[string]any) (stop func()) {
	if !c.Enabled(keyOnServerKeepalive) {
		return func() {}
	}
	interval := max(time.Duration(c.cfg.Snapshot().Float64(keyAliveInterval)*float64(time.Second)), minAliveInterval)
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// 每次保活各自在后台发送：上一次还在重试时，下一次照常按时发出，和官方版的定时器一致。
				wg.Add(1)
				go func() {
					defer wg.Done()
					c.keepaliveOnce(ctx, stats)
				}()
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { cancel(); wg.Wait() }) }
}

// keepaliveOnce 发一次保活；当前地址为空时跳过。
func (c *Client) keepaliveOnce(ctx context.Context, stats func() map[string]any) {
	url := c.cfg.Snapshot().Get(keyOnServerKeepalive)
	if url == "" {
		return
	}
	c.report(ctx, url, map[string]any{"data": stats()})
}

// RtpServerTimeout 发送 on_rtp_server_timeout：openRtpServer 开的收流端口在超时时间内一直没有数据，服务被移除时通知。
// 体里是端口、流标识、TCP 模式、是否复用端口和过滤用的 SSRC。不看响应，失败只记日志。
func (c *Client) RtpServerTimeout(ctx context.Context, localPort uint16, t media.MediaTuple, tcpMode int, reusePort bool, ssrc uint32) {
	if !c.Enabled(keyOnRtpServerTimeout) {
		return
	}
	c.report(ctx, c.cfg.Snapshot().Get(keyOnRtpServerTimeout), map[string]any{
		"local_port": localPort, "vhost": t.Vhost, "app": t.App, "stream_id": t.Stream,
		"tcp_mode": tcpMode, "re_use_port": reusePort, "ssrc": ssrc,
	})
}

// report 发送一次无需处理响应的回调，失败只记日志。
func (c *Client) report(ctx context.Context, url string, body map[string]any) {
	if _, err := c.Post(ctx, url, body); err != nil {
		slog.Warn("Hook 回调失败", "url", url, "err", err.Error())
	}
}

// StartReloadableKeepalive 给进程内宿主使用：启动后用管理 API 下发 Hook，也能启动定时上报。
// 独立 MediaServer 继续遵循只在进程启动时选定定时器的兼容行为。
func (c *Client) StartReloadableKeepalive(ctx context.Context, stats func() map[string]any) func() {
	ctx, cancel := context.WithCancel(ctx)
	changed := make(chan struct{}, 1)
	unsubscribe := c.cfg.OnReload(func(old, cur *config.Snapshot) {
		if old.Get("hook.enable") == cur.Get("hook.enable") &&
			old.Get(keyOnServerKeepalive) == cur.Get(keyOnServerKeepalive) &&
			old.Get(keyAliveInterval) == cur.Get(keyAliveInterval) {
			return
		}
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		stop := c.StartKeepalive(ctx, stats)
		defer func() { stop() }()
		for {
			select {
			case <-ctx.Done():
				return
			case <-changed:
				stop()
				stop = c.StartKeepalive(ctx, stats)
			}
		}
	}()
	return sync.OnceFunc(func() {
		unsubscribe()
		cancel()
		<-done
	})
}
