// Package httpclient 是 Go 版主动发出 HTTP 请求用的客户端（Hook 回调、拉流代理的 HTTP 类地址、下载等）。
//
// 它建立在标准库 net/http 之上，只在标准库默认行为与官方版对外效果不同的地方做薄封装：
//   - 请求头：固定带 Host、User-Agent、Accept、Accept-Language、Connection，有请求体时再带
//     Content-Length 和表单 Content-Type；调用方设置的头优先；不自动加 Accept-Encoding: gzip。
//   - 跳转：只跟随 301、302、303、307（308 等其他 3xx 当普通响应返回），同方法重发、不带请求体、不带调用方的头之外的新头。
//   - 结束与失败的判定：连接中途断开时，按「已收到的字节数」判成功还是失败，规则同官方版（见 settle）。
//   - 三种超时：等响应头、两次收到数据的间隔、整个请求的总时长，超时文字与官方版一致。
package httpclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/stat"
	"github.com/gowvp/go-zlmediakit/internal/version"
)

const (
	// DefaultHeaderTimeout 是等响应头（含连接）的默认超时，官方版默认 10 秒。
	DefaultHeaderTimeout = 10 * time.Second
	// DefaultBodyTimeout 是两次收到响应体数据之间的默认最长间隔，官方版默认 10 秒。
	DefaultBodyTimeout = 10 * time.Second
	// DefaultCharSet 是有请求体时 Content-Type 里的字符集，对应配置项 http.charSet 的默认值。
	DefaultCharSet = "utf-8"
	// maxRedirects 是跟随跳转的次数上限。官方版没有次数上限，只靠总超时兜底；
	// Go 版额外设一个很大的上限，避免没设总超时时两个地址互相跳转造成死循环。
	maxRedirects = 100
	// DefaultMaxBodyBytes 是响应体最多读多少字节：Hook、API 回调的响应都很小，限制上限防止对端无限发送耗尽内存。
	DefaultMaxBodyBytes = 64 << 20

	// 下面几条是官方版超时、失败时给出的错误文字，会出现在 addStreamProxy 的 msg 等对外位置，逐字保持一致；
	// errTextBodyTooLarge 是 Go 版自己的保护，官方版没有对应情形。
	errTextHeaderTimeout   = "wait http response header timeout"
	errTextBodyTimeout     = "wait http response body timeout"
	errTextCompleteTimeout = "wait http response complete timeout"
	errTextBodyTooLarge    = "response body too large"
	errTextNoBody          = "no body"
	errTextNoLocation      = "未找到Location字段(跳转url)"
	errTextEOF             = "end of file"
)

// errBodyTooLarge 表示响应体超过 MaxBodyBytes。
var errBodyTooLarge = errors.New(errTextBodyTooLarge)

// Error 是请求在网络层失败的原因：Text 是对外可见的错误文字，和官方版一致；
// Code 是官方版 SockException 的错误码（netx.Sock* 常量）。Hook 调用失败时错误文字要写成「码(文字)」，
// 所以要把码带出来；其他调用方只用 Error() 的文字。
type Error struct {
	Code int
	Text string
}

// Error 返回错误文字，不含错误码。
func (e *Error) Error() string { return e.Text }

// ErrCode 返回 err 对应的官方版错误码；不是本包按官方规则产生的错误时（比如地址非法）返回 netx.SockOther。
func ErrCode(err error) int {
	var he *Error
	if errors.As(err, &he) {
		return he.Code
	}
	return netx.SockOther
}

// timeoutError 构造官方版超时错误：错误码固定是超时，文字是三种超时说明之一。
func timeoutError(text string) *Error { return &Error{Code: netx.SockTimeout, Text: text} }

// Options 是一次请求的参数；零值就是官方版的默认行为。
type Options struct {
	Method string            // 请求方法，空表示 GET
	Header map[string]string // 调用方设置的头，名字不区分大小写，优先于默认头
	Body   []byte            // 请求体，非空时自动带 Content-Length 和表单 Content-Type
	// CharSet 是有请求体时 Content-Type 的字符集，空表示 DefaultCharSet。
	CharSet string
	// NoKeepAlive 为 true 时发 Connection: close 并在响应后关闭连接，默认长连接。
	NoKeepAlive bool
	// HeaderTimeout 是等响应头（含连接）的超时，0 表示 DefaultHeaderTimeout。
	HeaderTimeout time.Duration
	// BodyTimeout 是两次收到响应体数据的最长间隔，0 表示 DefaultBodyTimeout，负数表示不限制。
	BodyTimeout time.Duration
	// CompleteTimeout 是整个请求的总时长上限，大于 0 时取代前两个超时，0 表示不设总超时。
	CompleteTimeout time.Duration
	// MaxBodyBytes 是响应体的字节上限，0 表示 DefaultMaxBodyBytes。
	MaxBodyBytes int
	// IgnoreInvalidCert 为 true 时不校验 HTTPS 证书。
	IgnoreInvalidCert bool
}

// Response 是一次请求的结果。
type Response struct {
	Status int         // 状态码
	Header http.Header // 响应头
	Body   []byte      // 响应体
	URL    string      // 最终请求的地址（跟随跳转后与传入的不同）
}

// Client 复用底层连接，可以被多个 goroutine 同时使用。
type Client struct {
	Stats      *stat.Registry // 第一次请求前绑定，以实际连接为单位统计，不按请求次数累计。
	mu         sync.Mutex
	transports map[transportKey]*http.Transport
}

// transportKey 区分需要不同传输层配置的请求。
type transportKey struct {
	ignoreCert  bool
	noKeepAlive bool
	connect     time.Duration
}

// New 创建客户端。
func New() *Client {
	return &Client{transports: map[transportKey]*http.Transport{}}
}

// transport 取（必要时创建）与选项对应的传输层：不压缩、不走环境代理、连接超时取等响应头的超时。
func (c *Client) transport(o Options, connect time.Duration) *http.Transport {
	key := transportKey{ignoreCert: o.IgnoreInvalidCert, noKeepAlive: o.NoKeepAlive, connect: connect}
	c.mu.Lock()
	defer c.mu.Unlock()
	if tr, ok := c.transports[key]; ok {
		return tr
	}
	tr := &http.Transport{
		DisableCompression: true,
		DisableKeepAlives:  o.NoKeepAlive,
		DialContext:        netx.TrackDial((&net.Dialer{Timeout: connect}).DialContext, c.Stats),
		TLSClientConfig:    &tls.Config{InsecureSkipVerify: o.IgnoreInvalidCert}, // 对应官方版 ignoreInvalidCertificate，只在调用方明确要求时才不校验
		IdleConnTimeout:    90 * time.Second,
	}
	c.transports[key] = tr
	return tr
}

// call 是一次 Do 调用里各次请求（含跳转）共用的状态：取消函数、选项和等响应头的超时。
type call struct {
	ctx     context.Context
	cancel  context.CancelCauseFunc
	opts    Options
	hdrWait time.Duration
	client  *Client
}

// Do 发请求并读完响应体。失败时返回的错误文字与官方版一致；失败但已经满足「视为成功」的条件时按成功返回。
func (c *Client) Do(ctx context.Context, rawURL string, o Options) (*Response, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if o.CompleteTimeout > 0 {
		timer := time.AfterFunc(o.CompleteTimeout, func() { cancel(timeoutError(errTextCompleteTimeout)) })
		defer timer.Stop()
	}
	k := &call{ctx: ctx, cancel: cancel, opts: o, hdrWait: cmpOr(o.HeaderTimeout, DefaultHeaderTimeout), client: c}
	cur, body, method := rawURL, o.Body, cmpOr(o.Method, "GET")
	for hop := 0; ; hop++ {
		resp, err := k.once(cur, method, body)
		if err != nil {
			return nil, err
		}
		next, follow, err := redirectTarget(cur, resp)
		if err != nil {
			return nil, err
		}
		if !follow || hop >= maxRedirects {
			return resp, nil
		}
		cur, body = next, nil
	}
}

// cmpOr 返回第一个非零值。
func cmpOr[T comparable](vals ...T) T {
	var zero T
	for _, v := range vals {
		if v != zero {
			return v
		}
	}
	return zero
}

// once 发一次请求（不跟随跳转）并读完响应体。
func (k *call) once(rawURL, method string, body []byte) (*Response, error) {
	req, err := buildRequest(k.ctx, rawURL, method, body, k.opts)
	if err != nil {
		return nil, err
	}
	cl := &http.Client{
		Transport:     k.client.transport(k.opts, k.hdrWait),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if k.opts.CompleteTimeout > 0 {
		return k.finish(cl.Do(req))
	}
	hdrTimer := time.AfterFunc(k.hdrWait, func() { k.cancel(timeoutError(errTextHeaderTimeout)) })
	defer hdrTimer.Stop()
	resp, err := cl.Do(req)
	hdrTimer.Stop()
	return k.finish(resp, err)
}

// finish 把 net/http 的结果整理成 Response 或官方版风格的错误。
func (k *call) finish(resp *http.Response, err error) (*Response, error) {
	if err != nil {
		return nil, causeOr(k.ctx, err)
	}
	defer resp.Body.Close() // 尽力清理：响应体已经读完或放弃
	out := &Response{Status: resp.StatusCode, Header: resp.Header, URL: resp.Request.URL.String()}
	data, readErr := k.readBody(resp)
	out.Body = data
	if err := settle(k.ctx, resp, len(data), readErr); err != nil {
		return nil, err
	}
	return out, nil
}

// causeOr 在请求被我们自己取消（超时）时返回取消原因，否则把底层错误转成官方版的文字。
func causeOr(ctx context.Context, err error) error {
	if errors.Is(err, errBodyTooLarge) {
		return err
	}
	if c := context.Cause(ctx); c != nil && !errors.Is(c, context.Canceled) {
		return c
	}
	return &Error{Code: netx.SockErrCode(err), Text: netx.ErrText(err)}
}

// buildRequest 按官方版的规则组装请求：校验协议、拆出用户信息、写默认头与调用方的头；
// 没有请求体时不写 Content-Length（官方版只在请求体非空时才写）。
func buildRequest(ctx context.Context, rawURL, method string, body []byte, o Options) (*http.Request, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) || u.Host == "" {
		return nil, fmt.Errorf("非法的http url:%s", rawURL)
	}
	var rd io.Reader
	if len(body) > 0 {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		omitEmptyContentLength(req)
	}
	req.Header = defaultHeader(rawURL, body, o)
	req.Host = u.Host
	req.URL.User = nil
	if host := req.Header.Get("Host"); host != "" {
		req.Host = host
		req.Header.Del("Host")
	}
	return req, nil
}

// emptyBody 是没有任何内容的请求体读取器，只用来让标准库认为请求体的长度未知。
type emptyBody struct{}

// Read 立即返回 EOF，因为没有内容可读。
func (emptyBody) Read([]byte) (int, error) { return 0, io.EOF }

// Close 什么也不用做，因为没有占用任何资源。
func (emptyBody) Close() error { return nil }

// omitEmptyContentLength 让没有请求体的 POST、PUT、PATCH 不写 Content-Length 头。
// 标准库对这三个方法一定写「Content-Length: 0」，官方版只在请求体非空时才写，对端能看到差异。
// 做法是给请求一个长度未知的空体，并声明传输编码是 identity（不分块）：
// 标准库这时既不写 Content-Length，也不写 Transfer-Encoding；没有长度信息的请求按 HTTP 规则就是空体，连接照常复用。
// 其它方法标准库本来就不写，不用处理。
func omitEmptyContentLength(req *http.Request) {
	switch req.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
	default:
		return
	}
	req.Body = emptyBody{}
	req.GetBody = func() (io.ReadCloser, error) { return emptyBody{}, nil }
	req.ContentLength = 0
	req.TransferEncoding = []string{"identity"}
}

// rawUserInfo 取地址里 @ 之前的用户信息原文（不做百分号解码，官方版直接对这段文字做 Base64）。
func rawUserInfo(rawURL string) (string, bool) {
	_, rest, ok := strings.Cut(rawURL, "://")
	if !ok {
		return "", false
	}
	authority, _, _ := strings.Cut(rest, "/")
	info, _, found := strings.Cut(authority, "@")
	return info, found
}

// defaultHeader 生成请求头：先放调用方的头，再补官方版的默认头（已有的不覆盖）。
func defaultHeader(rawURL string, body []byte, o Options) http.Header {
	h := http.Header{}
	for k, v := range o.Header {
		h.Set(k, v)
	}
	add := func(k, v string) {
		if h.Get(k) == "" {
			h.Set(k, v)
		}
	}
	if auth, ok := rawUserInfo(rawURL); ok {
		add("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(auth)))
	}
	add("User-Agent", version.ServerName())
	add("Accept", "*/*")
	add("Accept-Language", "zh-CN,zh;q=0.8")
	conn := "keep-alive"
	if o.NoKeepAlive {
		conn = "close"
	}
	add("Connection", conn)
	if len(body) > 0 {
		add("Content-Type", "application/x-www-form-urlencoded; charset="+cmpOr(o.CharSet, DefaultCharSet))
	}
	return h
}

// redirectTarget 判断响应是不是要跟随的跳转：只认 301、302、303、307。
// 返回下一个地址和是否跟随；没有 Location 头时返回官方版的错误。
func redirectTarget(cur string, resp *Response) (string, bool, error) {
	switch resp.Status {
	case 301, 302, 303, 307:
	default:
		return "", false, nil
	}
	loc := resp.Header.Get("Location")
	base, err := url.Parse(cur)
	if err != nil || loc == "" {
		return "", false, errors.New(errTextNoLocation)
	}
	ref, err := url.Parse(loc)
	if err != nil {
		return "", false, errors.New(errTextNoLocation)
	}
	return base.ResolveReference(ref).String(), true, nil
}

// readBody 读响应体，每次读到数据就把「两次收数据的间隔」计时器重置；超过间隔取消请求并给出官方版的超时文字。
func (k *call) readBody(resp *http.Response) ([]byte, error) {
	idle := cmpOr(k.opts.BodyTimeout, DefaultBodyTimeout)
	var timer *time.Timer
	if idle > 0 && k.opts.CompleteTimeout <= 0 {
		timer = time.AfterFunc(idle, func() { k.cancel(timeoutError(errTextBodyTimeout)) })
		defer timer.Stop()
	}
	var buf bytes.Buffer
	chunk := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(chunk)
		if n > 0 {
			buf.Write(chunk[:n])
			if timer != nil {
				timer.Reset(idle)
			}
			if buf.Len() > cmpOr(k.opts.MaxBodyBytes, DefaultMaxBodyBytes) {
				return buf.Bytes(), errBodyTooLarge
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return buf.Bytes(), err
		}
	}
}

// settle 按官方版 onResponseCompleted_l 的规则判定读完响应体后算成功还是失败：
//   - 没有错误：HEAD 或 Content-Length 为 0 算成功；分块响应一个字节都没有算失败（"no body"）；
//     没有 Content-Length 也不是分块、读到连接关闭且一个字节都没收到，算失败（连接关闭）。
//   - 有错误（连接中途断开等）：没声明长度（读到连接关闭或分块）但收到过数据算成功；其余按失败，错误文字取底层错误或超时原因。
//     声明了 Content-Length 且收满的情况，net/http 读到约定长度就正常结束，不会走到这里。
func settle(ctx context.Context, resp *http.Response, got int, readErr error) error {
	chunked := len(resp.TransferEncoding) > 0 && resp.TransferEncoding[0] == "chunked"
	total := resp.ContentLength
	if readErr == nil {
		switch {
		case resp.Request.Method == http.MethodHead, total == 0:
			return nil
		case chunked && got == 0:
			return errors.New(errTextNoBody)
		case total < 0 && got == 0:
			return &Error{Code: netx.SockEOF, Text: errTextEOF}
		}
		return nil
	}
	if total < 0 && got > 0 {
		return nil
	}
	return causeOr(ctx, readErr)
}
