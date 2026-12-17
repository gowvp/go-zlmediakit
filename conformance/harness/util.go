package harness

import (
	"context"
	"time"
)

// contextWithTimeout 创建带超时的 context，供 HTTP 关闭与 docker 操作复用。
func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}
