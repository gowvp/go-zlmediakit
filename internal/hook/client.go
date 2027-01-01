// Package hook 是 Go 版向外部业务服务发送 Hook 回调的客户端，行为和官方版 do_http_hook 一致：
// 请求是 POST 加 JSON 体，体里自动带上 mediaServerId 和递增的 hook_index；
// 网络错误、状态码不是 200、响应不是 JSON、code 不是整数时按 hook.retry 重试，
// code 不是 0 表示业务拒绝，不重试。服务器级回调（启动、保活、退出）见 server.go。
package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/httpclient"
	"github.com/gowvp/go-zlmediakit/internal/jsonx"
)

const (
	// 下面几项是 Hook 相关的配置键。
	keyEnable     = "hook.enable"
	keyTimeout    = "hook.timeoutSec"
	keyRetry      = "hook.retry"
	keyRetryDelay = "hook.retry_delay"

	// bodyKeyMediaServerID 和 bodyKeyIndex 是官方版给每个 Hook 请求体自动加的两个字段。
	bodyKeyMediaServerID = "mediaServerId"
	bodyKeyIndex         = "hook_index"

	// vhostKey 是体里的虚拟主机字段；非空时请求头多带一个 X-VHOST。
	vhostKey = "vhost"

	contentTypeJSON = "application/json"
)

// Error 是一次 Hook 调用失败的原因。Msg 的文字格式沿用官方版（比如「[network err]:...」），
// 媒体类回调会把它原样回给客户端；Retryable 表示这种失败是否会触发重试。
type Error struct {
	Msg       string
	Retryable bool
}

// Error 返回失败原因文字。
func (e *Error) Error() string { return e.Msg }

// errNoReply 表示应答体是对象、null 之外的 JSON（数组、字符串、数字、布尔）：官方版读 code 时抛异常，回调永远不会被调用，
// 也不会重试。没有人在等应答的调用拿到它只记日志就够了；调用方在等应答的回调见 postAwait。
var errNoReply = &Error{Msg: "[json code]:response is not an object"}

// Client 发送 Hook 请求，可以被多个 goroutine 同时使用。
type Client struct {
	cfg   *config.Config
	http  *httpclient.Client
	index atomic.Uint64 // 下一个 hook_index，每次发出请求（含重试）加一
}

// New 创建 Hook 客户端；hc 为空时新建一个 HTTP 客户端。
func New(cfg *config.Config, hc *httpclient.Client) *Client {
	if hc == nil {
		hc = httpclient.New()
	}
	return &Client{cfg: cfg, http: hc}
}

// Enabled 返回总开关打开，且 url 对应的配置项（比如 hook.on_server_started）不为空。
func (c *Client) Enabled(urlKey string) bool {
	snap := c.cfg.Snapshot()
	return snap.Bool(keyEnable) && snap.Get(urlKey) != ""
}

// Post 向 url 发送一次 Hook 请求并按配置重试，成功（HTTP 200 且 code 为 0）返回解析后的响应对象；
// 失败返回 *Error；应答体不是对象时返回 errNoReply，不重试。body 不会被修改。重试期间 ctx 被取消时立即返回取消原因。
// 调用方在等应答的回调（鉴权类）要用 postAwait，其余回调用它，遇到失败只记日志。
func (c *Client) Post(ctx context.Context, url string, body map[string]any) (map[string]any, error) {
	return c.post(ctx, url, body, true)
}

// post 共用原 Hook 请求和重试语义；仅新流量报告选择关闭逐次失败日志。
func (c *Client) post(ctx context.Context, url string, body map[string]any, logRetries bool) (map[string]any, error) {
	snap := c.cfg.Snapshot()
	retries := int(snap.Uint32(keyRetry))
	delay := time.Duration(max(snap.Float64(keyRetryDelay), 0) * float64(time.Second))
	for attempt := 0; ; attempt++ {
		obj, err := c.once(ctx, url, body)
		var he *Error
		if err == nil || !errors.As(err, &he) || !he.Retryable || attempt >= retries {
			return obj, err
		}
		if logRetries {
			slog.Warn("Hook 调用失败，准备重试", "url", url, "err", err.Error(), "attempt", attempt+1)
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(delay):
		}
	}
}

// once 发一次请求：补上 mediaServerId 和 hook_index，按 hook.timeoutSec 设总超时，再解析响应。
func (c *Client) once(ctx context.Context, url string, body map[string]any) (map[string]any, error) {
	snap := c.cfg.Snapshot()
	payload := maps.Clone(body)
	if payload == nil {
		payload = map[string]any{}
	}
	payload[bodyKeyMediaServerID] = snap.Get(config.KeyMediaServerID)
	payload[bodyKeyIndex] = c.index.Add(1) - 1
	data, err := jsonx.Marshal(payload)
	if err != nil {
		return nil, &Error{Msg: "[marshal failed]:" + err.Error()}
	}
	header := map[string]string{"Content-Type": contentTypeJSON}
	if vhost, ok := payload[vhostKey].(string); ok && vhost != "" {
		header["X-VHOST"] = vhost
	}
	timeout := time.Duration(snap.Float64(keyTimeout) * float64(time.Second))
	ctx, finished := traceSent(ctx)
	defer finished()
	resp, err := c.http.Do(ctx, url, httpclient.Options{
		Method: "POST", Header: header, Body: data, CompleteTimeout: timeout, CharSet: snap.Get("http.charSet"),
	})
	if err != nil {
		return nil, &Error{Msg: networkErrText(err), Retryable: true}
	}
	return parseResponse(resp)
}

// postAwait 给调用方在等应答的回调用（推流、播放、HTTP 访问、Shell 登录、RTSP 取域和取密码）：和 Post 一样发请求，
// 只是应答体不是对象时，官方版的回调永远不会被调用，等候的一方（比如推流的 RTMP 连接）一直挂着，
// 所以这里同样挂起，直到 ctx 结束（连接断开）再返回取消原因。没有人在等的回调不能这样挂，否则每次都会留下一个永远等下去的 goroutine。
func (c *Client) postAwait(ctx context.Context, url string, body map[string]any) (map[string]any, error) {
	obj, err := c.Post(ctx, url, body)
	if errors.Is(err, errNoReply) {
		<-ctx.Done()
		return nil, context.Cause(ctx)
	}
	return obj, err
}

// networkErrText 写网络层失败的文字：官方版直接把 SockException 输出到文字里，格式是「错误码(原因)」，
// 比如超时是「[network err]:2(wait http response complete timeout)」。
func networkErrText(err error) string {
	return fmt.Sprintf("[network err]:%d(%s)", httpclient.ErrCode(err), err.Error())
}

// parseFailText 写应答体解析失败的文字：官方版用 jsoncpp 解析，报错原文带行列号和原因（多行，以换行结尾）。
// jsoncpp 也认为有错时用它的原文；jsoncpp 能解析而 jsonx.Parse 不接受的畸形写法（见 docs/deviations.md）
// 官方版根本不会报错，没有对应的原文，退回 jsonx.Parse 的报错。
func parseFailText(body []byte, err error) string {
	if text, failed := jsonx.ErrorText(body); failed {
		return text
	}
	return err.Error()
}

// parseResponse 按官方版 parse_http_response 判断一次响应：状态码必须是 200，体必须是 JSON 且 code 是整数，
// code 为 0 才算成功；code 非 0 是业务拒绝，不重试。
// 应答体是对象、null 之外的 JSON（数组、字符串、数字、布尔）时，官方版在读 code 时抛异常，回调永远不会被调用，也不重试；
// 这里返回 errNoReply，由调用方决定要不要像官方版那样一直等（见 postAwait）。
func parseResponse(resp *httpclient.Response) (map[string]any, error) {
	if resp.Status != 200 {
		return nil, &Error{Msg: "[bad http status code]:" + strconv.Itoa(resp.Status), Retryable: true}
	}
	v, err := jsonx.Parse(resp.Body)
	if err != nil {
		return nil, &Error{Msg: "[parse json failed]:" + parseFailText(resp.Body, err), Retryable: true}
	}
	obj, isObject := v.(map[string]any)
	if !isObject && v != nil {
		return nil, errNoReply
	}
	code, ok := jsonInt(obj["code"])
	if !ok {
		return nil, &Error{Msg: "[json code]:code not int:" + jsonText(obj["code"]), Retryable: true}
	}
	if code != 0 {
		return nil, &Error{Msg: fmt.Sprintf("[auth failed]: code:%d msg:%s", code, jsonText(obj["msg"]))}
	}
	return obj, nil
}

// jsonInt 判断 JSON 值能否当 64 位整数：整数、没有小数部分的浮点数都可以，字符串、布尔、null 不行（对应 jsoncpp 的 isInt64）。
func jsonInt(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	if i, err := n.Int64(); err == nil {
		return i, true
	}
	f, err := n.Float64()
	if err != nil || f != math.Trunc(f) || f < math.MinInt64 || f >= math.MaxInt64 {
		return 0, false
	}
	return int64(f), true
}

// jsonText 把一个 JSON 值按 jsoncpp 的写法转成文字（字符串带双引号，缺失是 null），去掉结尾换行。
// 官方版把 result["msg"] 直接流式输出到错误文字里，所以回给调用方的错误里字符串带着引号。
func jsonText(v any) string {
	b, err := jsonx.Marshal(v)
	if err != nil {
		return "null"
	}
	return strings.TrimRight(string(b), "\n")
}
