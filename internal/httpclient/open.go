package httpclient

import (
	"context"
	"io"
	"net/http"
	"time"
)

// streamResponse 是一次 Open 请求的结果：状态、头、最终地址和响应体流；读完必须关闭 Body。
type streamResponse struct {
	Status int
	Header http.Header
	URL    string
	Body   io.ReadCloser
}

// Open 发请求并返回响应体流（不在内存里缓冲整个响应），跳转规则与 Do 相同。
// 调用方读完 Body 后关闭即可；context 取消会中断读流。
func (c *Client) Open(ctx context.Context, rawURL string, o Options) (*streamResponse, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	var timer *time.Timer
	if o.CompleteTimeout > 0 {
		timer = time.AfterFunc(o.CompleteTimeout, func() { cancel(timeoutError(errTextCompleteTimeout)) })
	}
	release := func() {
		if timer != nil {
			timer.Stop()
		}
		cancel(nil)
	}
	k := &call{ctx: ctx, cancel: cancel, opts: o, hdrWait: cmpOr(o.HeaderTimeout, DefaultHeaderTimeout), client: c}
	method := cmpOr(o.Method, "GET")
	cur, body := rawURL, o.Body
	for hop := 0; ; hop++ {
		resp, err := k.openOnce(cur, method, body)
		if err != nil {
			release()
			return nil, err
		}
		next, follow, err := redirectTarget(cur, resp.meta())
		if err != nil {
			_ = resp.Body.Close() // 尽力清理：跳转目标解析失败
			release()
			return nil, err
		}
		if !follow || hop >= maxRedirects {
			resp.Body = &responseBody{resp.Body, release}
			return resp, nil
		}
		_ = resp.Body.Close() // 尽力清理：还要跟随跳转
		cur, body = next, nil
	}
}

type responseBody struct {
	io.ReadCloser
	release func()
}

// Close 让总超时覆盖读取正文的阶段，读完关闭后及时释放请求上下文和计时器。
func (b *responseBody) Close() error { defer b.release(); return b.ReadCloser.Close() }

// meta 把 streamResponse 整理成 redirectTarget 需要的 Response 形状。
func (s *streamResponse) meta() *Response {
	return &Response{Status: s.Status, Header: s.Header, URL: s.URL}
}

// openOnce 发一次请求（不跟随跳转），响应体以流形式返回。
func (k *call) openOnce(rawURL, method string, body []byte) (*streamResponse, error) {
	req, err := buildRequest(k.ctx, rawURL, method, body, k.opts)
	if err != nil {
		return nil, err
	}
	cl := &http.Client{
		Transport:     k.client.transport(k.opts, k.hdrWait),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if k.opts.CompleteTimeout > 0 {
		return k.openFinish(cl.Do(req))
	}
	hdrTimer := time.AfterFunc(k.hdrWait, func() { k.cancel(timeoutError(errTextHeaderTimeout)) })
	defer hdrTimer.Stop()
	return k.openFinish(cl.Do(req))
}

// openFinish 检查响应头错误，成功时返回未读的 Body 流。
func (k *call) openFinish(resp *http.Response, err error) (*streamResponse, error) {
	if err != nil {
		return nil, causeOr(k.ctx, err)
	}
	return &streamResponse{
		Status: resp.StatusCode,
		Header: resp.Header,
		URL:    resp.Request.URL.String(),
		Body:   resp.Body,
	}, nil
}
