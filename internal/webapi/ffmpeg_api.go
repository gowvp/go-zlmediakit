// Package webapi 实现对外暴露的 HTTP 管理控制接口。
package webapi

import (
	"context"
	"errors"

	"github.com/gowvp/go-zlmediakit/internal/config"
)

// registerFFmpegAPIs 登记 FFmpegSource 相关所有路由。
func (a *API) registerFFmpegAPIs() {
	a.register("/index/api/addFFmpegSource", a.addFFmpegSource)
	a.register("/index/api/delFFmpegSource", a.delFFmpegSource)
	a.register("/index/api/listFFmpegSource", a.listFFmpegSource)
}

// addFFmpegSource 启动 ffmpeg 子进程拉取外部源并推流回本机。
func (a *API) addFFmpegSource(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"src_url","dst_url","timeout_ms"`); err != nil {
		return err
	}

	timeoutMs := config.Int(c.Value("timeout_ms"))
	enableHLS := config.Int(c.Value("enable_hls")) != 0
	enableMP4 := config.Int(c.Value("enable_mp4")) != 0
	cmdKey := c.Value("ffmpeg_cmd_key")

	key, err := a.ffmpeg.AddSource(c.Value("src_url"), c.Value("dst_url"), timeoutMs, enableHLS, enableMP4, cmdKey)
	if errors.Is(err, context.Canceled) {
		// 官方版在启动中被删除时不再触发完成回调，等请求方断开再释放处理协程。
		<-c.r.Context().Done()
		c.replied = true
		return nil
	}
	if err != nil {
		c.val["code"] = codeOtherFailed
		c.val["msg"] = err.Error()
		return nil
	}

	c.val["code"] = codeSuccess
	c.val["data"] = map[string]any{"key": key}
	return nil
}

// delFFmpegSource 停止并注销指定的 ffmpeg 拉流子进程。
func (a *API) delFFmpegSource(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"key"`); err != nil {
		return err
	}

	flag := a.ffmpeg.DelSource(c.Value("key"))
	c.val["code"] = codeSuccess
	c.val["data"] = map[string]any{"flag": flag}
	return nil
}

// listFFmpegSource 列出当前所有活动的 ffmpeg 拉流子进程。
func (a *API) listFFmpegSource(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}

	list := a.ffmpeg.ListSource()
	c.val["code"] = codeSuccess
	if len(list) > 0 {
		c.val["data"] = list
	}
	return nil
}
