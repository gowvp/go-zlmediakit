package httpclient

import (
	"context"
	"crypto/md5"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
)

// downloadPath 未指定文件名时使用官方的可执行文件目录和 URL 摘要，便于重复下载复用同一个文件。
func downloadPath(raw, path string) (string, error) {
	if path != "" {
		return path, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(exe), "HttpDownloader", fmt.Sprintf("%x", md5.Sum([]byte(raw)))), nil
}

// Download 按上游 HttpDownloader 的追加模式写入，续传从最后一个字节请求，重叠字节也追加到末尾。
func (c *Client) Download(ctx context.Context, raw, path string, resume bool) error {
	dest, err := downloadPath(raw, path)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return fmt.Errorf("打开文件失败:%s", path)
	}
	flag := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if resume {
		flag = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	f, err := os.OpenFile(dest, flag, 0644)
	if err != nil {
		return fmt.Errorf("打开文件失败:%s", path)
	}
	defer f.Close() // 尽力清理：关闭下载文件
	var opts Options
	if resume {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		opts.Header = map[string]string{"Range": "bytes=" + strconv.FormatInt(max(0, info.Size()-1), 10) + "-"}
	}
	resp, err := c.Open(ctx, raw, opts)
	if err != nil {
		return err
	}
	defer resp.Body.Close() // 尽力清理：关闭下载连接
	if resp.Status != http.StatusOK && resp.Status != http.StatusPartialContent {
		return fmt.Errorf("bad http status: %d", resp.Status)
	}
	if _, err = io.Copy(f, resp.Body); err != nil {
		return err
	}
	return f.Sync()
}
