package webapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
	"github.com/gowvp/go-zlmediakit/internal/webrtc"
)

// 官方只接受超过 0.1 秒的自定义握手时限，其他值用客户端默认时限。
const minPushTimeout = 0.1

// registerPusherAPIs 集中登记控制和查询接口，让同一个服务共用任务表。
func (a *API) registerPusherAPIs() {
	a.register("/index/api/addStreamPusherProxy", (*call).addStreamPusherProxy)
	a.register("/index/api/delStreamPusherProxy", (*call).delStreamPusherProxy)
	a.register("/index/api/getProxyPusherInfo", (*call).getProxyPusherInfo)
	a.register("/index/api/listStreamPusherProxy", (*call).listStreamPusherProxy)
}

// pushOptions 沿用配置项的数值转换规则，明确区分没传重试次数和显式传零。
func (c *call) pushOptions() proxy.PushOptions {
	o := proxy.PushOptions{
		Schema: c.Value("schema"), URL: c.Value("dst_url"), Retry: -1, RTPType: config.Int(c.Value("rtp_type")),
		Tuple: media.MediaTuple{Vhost: c.Value("vhost"), App: c.Value("app"), Stream: c.Value("stream")},
	}
	if n := c.Value("retry_count"); n != "" {
		o.Retry = config.Int(n)
	}
	if sec := config.Float32(c.Value("timeout_sec")); sec > minPushTimeout {
		o.Timeout = time.Duration(sec*1000) * time.Millisecond
	}
	return o
}

// addStreamPusherProxy 等第一次发布完成再答复，普通推流失败仍然允许复用 HTTP 连接。
func (c *call) addStreamPusherProxy() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"schema", "vhost", "app", "stream", "dst_url"`); err != nil {
		return err
	}
	key, err := c.api.pushers.Add(c.r.Context(), c.pushOptions())
	if err == nil {
		c.val["data"] = map[string]any{"key": key}
		return nil
	}
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		err = errors.New("connection refused")
	}
	c.val["code"] = codeOtherFailed
	c.val["msg"] = err.Error()
	return nil
}

// pushLocal 只从实际注册的同协议媒体源订阅；错误的目标协议不能误报发布成功。
func (a *API) pushLocal(ctx context.Context, s proxy.PushSession) error {
	scheme, _, _ := strings.Cut(s.URL, "://")
	switch strings.ToLower(scheme) {
	case "rtmp", "rtmps":
		src, ok := s.Source.Attachment().(rtmp.Source)
		if !ok || s.Schema != media.SchemaRTMP {
			break
		}
		p := rtmp.NewPusher(s.URL)
		p.Published, p.Counter, p.Timeout = s.Published, s.Counter, s.Timeout
		return p.PushFrom(ctx, src)
	case "webrtc", "webrtcs":
		if s.Schema != media.SchemaRTSP {
			break
		}
		return webrtc.PushSource(ctx, s, a.cfg.Snapshot())
	case "rtsp", "rtsps":
		if s.Schema != media.SchemaRTSP {
			break
		}
		p := rtsp.NewPusher(s.URL)
		p.Published, p.Counter, p.Timeout = s.Published, s.Counter, s.Timeout
		p.UDP = s.RTPType == 1
		return p.PushSource(ctx, s.Source)
	default:
		return &apiError{code: codeException, msg: fmt.Sprintf("not supported push schema:%s", scheme)}
	}
	return &apiError{code: codeException, msg: " media source (schema) and  push url not match"}
}

// delStreamPusherProxy 只注销指定目标，重复删除时用 flag 表示任务已不存在。
func (c *call) delStreamPusherProxy() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"key"`); err != nil {
		return err
	}
	c.val["data"] = map[string]any{"flag": c.api.pushers.Delete(c.Value("key"))}
	return nil
}

// pushInfo 详情和列表共用同一套统计字段，只有列表额外包含任务键。
func pushInfo(p proxy.PushInfo) map[string]any {
	return map[string]any{"status": p.Status, "url": p.URL, "rePublishCount": p.Retries, "liveSecs": p.Live,
		"bytesSpeed": p.Speed, "totalBytes": p.Total, "src": map[string]any{"vhost": p.Src.Vhost, "app": p.Src.App, "stream": p.Src.Stream, "params": p.Src.Params}}
}

// getProxyPusherInfo 返回单个任务的实时状态，查不到时遵循详情接口专用的错误码。
func (c *call) getProxyPusherInfo() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"key"`); err != nil {
		return err
	}
	list := c.api.pushers.List(c.Value("key"))
	if len(list) == 0 {
		return &apiError{code: codeNotFound, msg: "can not find pusher"}
	}
	c.val["data"] = pushInfo(list[0])
	return nil
}

// listStreamPusherProxy 未指定键且列表为空时省略 data，指定不存在的键则返回异常。
func (c *call) listStreamPusherProxy() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	key := c.Value("key")
	list := c.api.pushers.List(key)
	if len(list) == 0 {
		if key != "" {
			return &apiError{code: codeException, msg: "key not found: " + key}
		}
		return nil
	}
	items := make([]map[string]any, len(list))
	for i, p := range list {
		items[i] = pushInfo(p)
		items[i]["key"] = p.Key
	}
	c.val["data"] = items
	return nil
}
