package hlsplayer

import (
	"context"
	"net/http"

	"github.com/gowvp/go-zlmediakit/internal/httpclient"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
)

// HTTPPuller 从 HTTP/HTTPS 地址持续读取 MPEG-TS 并解复用。
type HTTPPuller struct {
	URL    string
	Client *httpclient.Client
}

// NewHTTPPuller 创建 HTTP-TS 拉流播放器。
func NewHTTPPuller(url string, c *httpclient.Client) *HTTPPuller {
	if c == nil {
		c = httpclient.New()
	}
	return &HTTPPuller{URL: url, Client: c}
}

// Run 实现 proxy.Puller：打开流并边读边解复用。
func (p *HTTPPuller) Run(ctx context.Context, sink proxy.MediaSink) error {
	resp, err := p.Client.Open(ctx, p.URL, httpclient.Options{})
	if err != nil {
		return err
	}
	defer resp.Body.Close() // 尽力清理：读流结束
	if resp.Status != http.StatusOK && resp.Status != http.StatusPartialContent {
		return errHTTPStatus(resp.Status)
	}
	dec := newTSToSink(sink)
	return dec.consumeStream(proxy.TrackPullBody(sink, resp.Body))
}
