// Package cluster 把缺流事件交给已有拉流代理，和接口创建的代理共用流名和生命周期。
package cluster

import (
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
)

// originLimit 对应 WebHook.cpp 中 snprintf 可写入的 URL 字节数，不含结尾的空字符。
const originLimit = 1023

// Bind 按进程轮转起点，配置随缺流事件重新读取。官方镜像收到源站 404 时只请求一个地址，
// 下一次缺流才换源，见 TestClusterRotate。代理握手异步完成，避免阻塞注册表的其他订阅者。
func Bind(reg *media.Registry, cfg *config.Config, add func(proxy.Options, bool) (string, error)) func() {
	var index atomic.Uint32
	return reg.NotFound.Subscribe(func(e media.NotFoundEvent) {
		snap := cfg.Snapshot()
		var urls []string
		for part := range strings.SplitSeq(snap.Get("cluster.origin_url"), ";") {
			if u := strings.TrimSpace(part); u != "" {
				urls = append(urls, u)
			}
		}
		if len(urls) == 0 {
			return
		}
		start := int(uint8(index.Add(1)-1)) % len(urls)
		opt := proxy.Options{
			MediaTuple: e.Info.MediaTuple, URL: originURL(urls[start], e.Info),
			RetryCount: snap.Int("cluster.retry_count"),
			Timeout:    time.Duration(snap.Float64("cluster.timeout_sec") * float64(time.Second) / float64(len(urls))),
			Protocol:   media.NewProtocolOption(snap),
		}
		opt.Protocol.EnableMP4 = false
		opt.Protocol.EnableHLS = opt.Protocol.EnableHLS || e.Info.Schema == media.SchemaHLS
		go func() {
			if _, err := add(opt, false); err != nil && !errors.Is(err, proxy.ErrStreamExists) && e.Reject != nil {
				e.Reject()
			}
		}()
	})
}

// originURL 只展开模板里的 %s 和 %% ，避免把流名或 URL 编码当成新的格式指令。按模板长度线性扫描。
func originURL(raw string, info media.MediaInfo) string {
	var b strings.Builder
	args := []string{info.App, info.Stream}
	for len(raw) > 0 && b.Len() < originLimit {
		switch {
		case strings.HasPrefix(raw, "%%"):
			b.WriteByte('%')
			raw = raw[2:]
		case strings.HasPrefix(raw, "%s") && len(args) > 0:
			b.WriteString(args[0])
			args = args[1:]
			raw = raw[2:]
		default:
			b.WriteByte(raw[0])
			raw = raw[1:]
		}
	}
	u := b.String()[:min(b.Len(), originLimit)]
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	return u + sep + "edge=1&vhost=" + info.Vhost + "&" + info.Params
}
