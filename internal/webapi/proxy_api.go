// Package webapi 实现拉流代理相关的 WebAPI 控制与状态查询接口。
package webapi

import (
	"errors"
	"math"
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/webrtc"
)

const (
	// WebApi.cpp 只对超过 0.1 秒的请求覆盖默认超时。
	proxyMinTimeout = 0.1
	// 先检查能否转换为 Duration，避免不同平台浮点溢出的结果不同。
	proxyMaxTimeout = float64(math.MaxInt64) / float64(time.Second)
)

// registerProxyAPIs 登记拉流代理相关的所有路由。
func (a *API) registerProxyAPIs() {
	a.register("/index/api/addStreamProxy", a.addStreamProxy)
	a.register("/index/api/delStreamProxy", a.delStreamProxy)
	a.register("/index/api/listStreamProxy", a.listStreamProxy)
	a.register("/index/api/getProxyInfo", a.getProxyInfo)
	a.register("/index/api/getWebrtcProxyPlayerInfo", a.getWebrtcProxyPlayerInfo)
	a.register("/index/api/pauseStream", a.controlProxy)
	a.register("/index/api/seekStream", a.controlProxy)
	a.register("/index/api/setStreamSpeed", a.controlProxy)
}

// addStreamProxy 动态添加拉流代理。
func (a *API) addStreamProxy(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"vhost","app","stream","url"`); err != nil {
		return err
	}

	opt := proxy.Options{
		MediaTuple: media.MediaTuple{Vhost: c.Value("vhost"), App: c.Value("app"), Stream: c.Value("stream")},
		URL:        c.Value("url"), RTPType: config.Int(c.Value("rtp_type")), RetryCount: -1,
		Protocol: media.NewProtocolOption(a.cfg.Snapshot()),
	}
	opt.Protocol.Load(c.args.pairs())
	if rc := c.Value("retry_count"); rc != "" {
		opt.RetryCount = config.Int(rc)
	}
	switch timeout := config.Float64(c.Value("timeout_sec")); {
	case timeout >= proxyMaxTimeout:
		// 官方差分用例 value/overflow 的握手直接超时，不能回落到默认时限。
		opt.Timeout = -1
	case timeout > proxyMinTimeout:
		opt.Timeout = time.Duration(timeout * float64(time.Second))
	}
	force := config.Bool(c.Value("force"))
	key, err := a.opts.Proxy.AddStreamProxy(opt, force)
	if err != nil {
		c.val["code"] = codeOtherFailed
		c.val["msg"] = err.Error()
		return nil
	}

	c.val["data"] = map[string]any{"key": key}
	return nil
}

// delStreamProxy 删除指定的拉流代理。
func (a *API) delStreamProxy(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"key"`); err != nil {
		return err
	}

	flag := a.opts.Proxy.DelStreamProxy(c.Value("key"))
	c.val["data"] = map[string]any{"flag": flag}
	return nil
}

// listStreamProxy 列出所有拉流代理。
func (a *API) listStreamProxy(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	key := c.Value("key")
	list, err := a.opts.Proxy.ListStreamProxy(key)
	if err != nil {
		return &apiError{code: codeException, msg: err.Error()}
	}
	c.val["code"] = codeSuccess
	if len(list) > 0 {
		c.val["data"] = list
	}
	return nil
}

// getProxyInfo 获取指定代理的详细信息。
func (a *API) getProxyInfo(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"key"`); err != nil {
		return err
	}

	info, ok := a.opts.Proxy.GetProxyInfo(c.Value("key"))
	if !ok {
		return &apiError{code: codeNotFound, msg: "can not find the proxy"}
	}
	c.val["data"] = info
	return nil
}

// controlProxy 先判断请求格式，再做鉴权和参数检查，保证错误优先级与官方一致。
func (a *API) controlProxy(c *call) error {
	if !strings.Contains(c.r.Header.Get("Content-Type"), jsonContentType) {
		return &apiError{code: codeInvalidArgs, msg: "该接口只支持json格式的请求"}
	}
	if err := c.checkSecret(); err != nil {
		return err
	}
	if !strings.HasPrefix(c.r.Header.Get("Content-Type"), jsonContentType) {
		addJSONArgs(c.args, c.r.Request)
	}
	names := `"vhost", "app", "stream"`
	if strings.EqualFold(c.path, "/index/api/setStreamSpeed") {
		names += `, "speed"`
	}
	if err := c.require(names); err != nil {
		return err
	}
	key := media.MediaTuple{Vhost: c.Value("vhost"), App: c.Value("app"), Stream: c.Value("stream")}.ShortURL()
	var err error
	switch {
	case strings.EqualFold(c.path, "/index/api/pauseStream"):
		pause := c.Value("pause") == "" || config.Bool(c.Value("pause"))
		err = a.opts.Proxy.Control(key, &pause, nil, nil)
	case strings.EqualFold(c.path, "/index/api/seekStream"):
		pos := config.Uint32(c.Value("position"))
		err = a.opts.Proxy.Control(key, nil, &pos, nil)
	default:
		speed := config.Float64(c.Value("speed"))
		err = a.opts.Proxy.Control(key, nil, nil, &speed)
	}
	if errors.Is(err, proxy.ErrProxyNotFound) {
		return &apiError{code: codeNotFound, msg: err.Error()}
	}
	if err != nil {
		return &apiError{code: codeOtherFailed, msg: err.Error()}
	}
	c.val["result"], c.val["msg"] = 0, "success"
	return nil
}

// getWebrtcProxyPlayerInfo 依据同一个代理任务的实际类型和连接状态返回官方查询结果。
func (a *API) getWebrtcProxyPlayerInfo(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"key"`); err != nil {
		return err
	}
	key := c.Value("key")
	player, ok := a.opts.Proxy.Player(key)
	if !ok {
		return &apiError{code: codeNotFound, msg: "Stream proxy not found"}
	}
	if player == nil {
		return &apiError{code: codeOtherFailed, msg: "Media player not found"}
	}
	rtc, ok := player.(*webrtc.Puller)
	if !ok {
		return &apiError{code: codeOtherFailed, msg: "Stream proxy is not WebRTC type"}
	}
	info, err := rtc.TransportInfo()
	if err != nil {
		return &apiError{code: codeOtherFailed, msg: err.Error()}
	}
	info["stream_key"] = key
	c.val["data"], c.val["msg"] = info, "success"
	return nil
}
