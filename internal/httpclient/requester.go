package httpclient

import (
	"context"
	"maps"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/jsonx"
)

// Requester 在 Client 之上提供带重试的 API 请求：失败时按官方 HttpRequester 延迟重发。
type Requester struct {
	Client     *Client
	MaxRetry   int           // 最多重试次数，0 表示不重试
	RetryDelay time.Duration // 两次重试的间隔，0 表示 2 秒
}

// NewRequester 创建请求器；client 为空则用 New() 的默认客户端。
func NewRequester(client *Client) *Requester {
	if client == nil {
		client = New()
	}
	return &Requester{Client: client, RetryDelay: 2 * time.Second}
}

// Do 发请求并在网络失败时重试；HTTP 4xx/5xx 不重试，原样返回 Response。
func (r *Requester) Do(ctx context.Context, url string, opts Options) (*Response, error) {
	delay := r.RetryDelay
	if delay <= 0 {
		delay = 2 * time.Second
	}
	var last error
	for attempt := 0; attempt <= max(0, r.MaxRetry); attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		resp, err := r.Client.Do(ctx, url, opts)
		if err == nil {
			return resp, nil
		}
		last = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, last
}

// ParseJSON 用 jsonx 解析响应体（兼容 Hook/API 里常见的宽松 JSON）。
func ParseJSON(body []byte) (any, error) {
	return jsonx.Parse(body)
}

// Upload 用 multipart/form-data 上传文件，字段布局与官方 HttpMultiFormBody 一致。
func (c *Client) Upload(ctx context.Context, url string, up MultipartUpload, extra Options) (*Response, error) {
	body, ct, err := BuildMultipartBody(up)
	if err != nil {
		return nil, err
	}
	opts := extra
	opts.Header = maps.Clone(extra.Header)
	opts.Method = "POST"
	opts.Body = body
	if opts.Header == nil {
		opts.Header = map[string]string{}
	}
	if opts.Header["Content-Type"] == "" {
		opts.Header["Content-Type"] = ct
	}
	return c.Do(ctx, url, opts)
}
