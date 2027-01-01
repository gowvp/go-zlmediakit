package hook

import (
	"context"
	"log/slog"
	"math"
	"net/url"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/traffic"
)

const (
	// 统计周期默认 30 秒；限制最小周期，避免回调本身成为 IO 负担。
	defaultTrafficInterval = 30 * time.Second
	minTrafficInterval     = time.Second
	maxTrafficInterval     = time.Hour
	trafficWarningInterval = time.Minute
)

type trafficTarget struct {
	url      string
	interval time.Duration
}

// trafficTargetFrom 只在 Hook 总开关打开且扩展地址有效时启动统计；非法周期回到安全默认值。
func trafficTargetFrom(snap *config.Snapshot) trafficTarget {
	if !snap.Bool(keyEnable) {
		return trafficTarget{}
	}
	address := snap.Get(config.KeyTrafficHook)
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return trafficTarget{}
	}
	interval := defaultTrafficInterval
	if seconds := snap.Float64(config.KeyTrafficInterval); seconds > 0 && !math.IsInf(seconds, 0) && !math.IsNaN(seconds) {
		interval = time.Duration(min(max(seconds, minTrafficInterval.Seconds()), maxTrafficInterval.Seconds()) * float64(time.Second))
	}
	return trafficTarget{url: address, interval: interval}
}

// StartTraffic 在配置变更时串行管理统计周期和独立上报协程。
// 无回调地址时没有 Tracker、定时器或报告协程；切换地址/禁用时丢弃旧周期，不让失效会话继续计数。
// 允许超长：集中管理订阅、开关生命周期与并发关闭。
func (c *Client) StartTraffic(ctx context.Context, gate *traffic.Gate) func() {
	var mu sync.Mutex
	var current trafficTarget
	var stop func()
	closed := false
	reconcile := func() {
		mu.Lock()
		defer mu.Unlock()
		target := trafficTargetFrom(c.cfg.Snapshot())
		if closed || target == current {
			return
		}
		if stop != nil {
			stop()
			stop = nil
		}
		if current.url != target.url {
			gate.Disable()
		}
		current = target
		if target.url != "" {
			gate.Enable()
			stop = c.startTrafficReporter(ctx, gate, target)
		}
	}
	unsub := c.cfg.OnReload(func(_, _ *config.Snapshot) { reconcile() })
	reconcile()
	return sync.OnceFunc(func() {
		unsub()
		mu.Lock()
		defer mu.Unlock()
		closed = true
		if stop != nil {
			stop()
		}
		gate.Disable()
	})
}

// sampleValue 去掉采样时间，仅在累计值、会话数或生命周期变化时触发上报。
type sampleValue struct {
	generation        string
	lifecycle         uint64
	inbound, outbound uint64
	active            int
}

// sampleState 用于与上一份已确认快照比较；只有上报协程访问，不增加收发路径同步操作。
func sampleState(s traffic.Snapshot) map[traffic.Key]sampleValue {
	out := make(map[traffic.Key]sampleValue, len(s.Data))
	for _, row := range s.Data {
		out[row.Key] = sampleValue{row.Generation, row.Lifecycle, row.InboundBytes, row.OutboundBytes, row.ActiveSessions}
	}
	return out
}

// startTrafficReporter 仅在启用状态运行，一个协程串行发送和重试，避免慢回调积压协程。
// 允许超长：采样、请求、失败限频和确认回收须保持在同一串行循环。
func (c *Client) startTrafficReporter(ctx context.Context, gate *traffic.Gate, target trafficTarget) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	// 独立 hook_index 不改变原有回调的序列。共享原 HTTP 客户端能力和超时。
	reporter := New(c.cfg, c.http)
	go func() {
		defer close(done)
		ticker := time.NewTicker(target.interval)
		defer ticker.Stop()
		var last map[traffic.Key]sampleValue
		var evictions uint64
		var nextWarning time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				snap := gate.Snapshot()
				state := sampleState(snap)
				if !snap.Enabled || equalTrafficState(last, state) && snap.Evictions == evictions {
					continue
				}
				body := snap.Payload()
				body["freshEpoch"] = snap.FreshEpoch
				if _, err := reporter.post(ctx, target.url, body, false); err != nil {
					if now := time.Now(); ctx.Err() == nil && !now.Before(nextWarning) {
						slog.Warn("流量统计回调失败，下次继续累计", "err", err)
						nextWarning = now.Add(trafficWarningInterval)
					}
					continue
				}
				for _, key := range gate.Acknowledge(snap) {
					delete(state, key)
				}
				last, evictions = state, snap.Evictions
			}
		}
	}()
	return func() { cancel(); <-done }
}

// equalTrafficState 比较真实计数，不把变化的 sampledAt/updatedAt 误判为新数据。
func equalTrafficState(a, b map[traffic.Key]sampleValue) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}
