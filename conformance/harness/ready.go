package harness

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const readyLogTailBytes = 4 << 10

// waitServerReady 在默认超时下轮询 getApiList，直到服务可用。
func waitServerReady(srv Server) error {
	return waitServerReadyWith(srv, ServerReadyTimeout, 300*time.Millisecond)
}

// waitServerReadyWith 按给定超时与间隔轮询，进程提前退出或超时时附带日志片段。
func waitServerReadyWith(srv Server, timeout, interval time.Duration) error {
	client := &http.Client{Timeout: 5 * time.Second}
	endpoint := srv.HTTPBaseURL() + "/index/api/getApiList?secret=" + url.QueryEscape(srv.Secret())
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		if aliveErr := srv.Alive(); aliveErr != nil {
			return fmt.Errorf("MediaServer 已退出: %w\n%s", aliveErr, tailLogs(srv.Logs(), readyLogTailBytes))
		}
		resp, err := client.Get(endpoint)
		if err != nil {
			lastErr = err
			time.Sleep(interval)
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		closeErr := resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			if closeErr != nil {
				lastErr = fmt.Errorf("%v; 关闭响应体: %w", lastErr, closeErr)
			}
			time.Sleep(interval)
			continue
		}
		if closeErr != nil {
			lastErr = closeErr
			time.Sleep(interval)
			continue
		}
		if resp.StatusCode == http.StatusOK {
			return nil
		}
		lastErr = fmt.Errorf("status=%d body=%q", resp.StatusCode, string(body))
		time.Sleep(interval)
	}
	return fmt.Errorf("getApiList 超时: %v\n%s", lastErr, tailLogs(srv.Logs(), readyLogTailBytes))
}

// tailLogs 截取日志末尾最多 maxBytes 字符，避免错误信息过长。
func tailLogs(logs string, maxBytes int) string {
	return logs[max(0, len(logs)-maxBytes):]
}
