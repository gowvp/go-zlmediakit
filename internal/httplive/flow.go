package httplive

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/traffic"
	"github.com/gowvp/go-zlmediakit/internal/wsx"
)

// liveFlow 由单个播放协程累计字节，HTTP 和 WS 各有一个退出点，避免清理时重复报告。
type liveFlow struct {
	started time.Time
	total   uint64
	traffic *traffic.Counter
}

// streamReader 在复制响应正文时计数，不把 HTTP 响应头算作媒体流量。
type streamReader struct {
	io.ReadCloser
	flow *liveFlow
}

// Read 保留管道结束时的原始错误，最后一次读到的字节仍计入统计。
func (r streamReader) Read(buf []byte) (int, error) {
	n, err := r.ReadCloser.Read(buf)
	r.flow.total += uint64(n)
	return n, err
}

// reportFlow 只在会话结束时读取生效阈值。回调独立于已取消的请求，重试不会阻塞关闭连接。
func (h *Handler) reportFlow(flow *liveFlow, info media.MediaInfo, sock media.SockInfo) {
	if h.hooks == nil || !h.hooks.FlowThresholdReached(flow.total) {
		return
	}
	go h.hooks.FlowReport(context.Background(), info, hook.SessionFrom(&sock), flow.total, uint64(time.Since(flow.started)/time.Second), true)
}

// watchWS 在源没有新帧时也监听观众关闭，及时解除订阅。播放退出后连接关闭会结束读循环。
func watchWS(conn *wsx.Conn, cancel context.CancelFunc) {
	defer cancel()
	if err := conn.Serve(); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, wsx.ErrPeerClosed) {
		slog.Debug("直播观众断开", "err", err)
	}
}
