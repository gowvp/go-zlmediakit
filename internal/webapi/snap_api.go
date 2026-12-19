package webapi

import (
	"net/http"
	"path/filepath"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
)

// registerSnapAPIs 登记截图相关的两个接口：getSnap 和 deleteSnapDirectory。
func (a *API) registerSnapAPIs() {
	a.register("/index/api/getSnap", (*call).getSnap)
	a.register("/index/api/deleteSnapDirectory", (*call).deleteSnapDirectory)
}

// getSnap 对应 /index/api/getSnap：先查密钥和必填参数，再取实时截图或缓存里的截图。
// 成功和失败回的都不是 JSON，而是图片（失败时是默认截图）或一段纯文本，所以直接按文件或文本回复；
// 参数按官方版的读法转换：timeout_sec 按 float、expire_sec 按 int。
func (c *call) getSnap() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"url", "timeout_sec", "expire_sec"`); err != nil {
		return err
	}
	timeout := float64(config.Float32(c.Value("timeout_sec")))
	expire := config.Int(c.Value("expire_sec"))
	resp := c.api.snap.Snap(c.Value("url"), timeout, expire)
	contentType := httpx.Header{Name: "Content-Type", Value: httpx.FileContentType(resp.TypeName)}
	if resp.Text != nil {
		c.replyRaw(http.StatusOK, []httpx.Header{contentType}, resp.Text)
		return nil
	}
	c.sendFile(fileReply{path: filepath.FromSlash(resp.Path), extra: []httpx.Header{contentType}})
	return nil
}

// deleteSnapDirectory 对应 /index/api/deleteSnapDirectory：删除 vhost/app/stream（可选再加 file）对应的截图目录或文件。
// 目标不存在、删除失败都回成功，和官方版一样。
func (c *call) deleteSnapDirectory() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"vhost", "app", "stream"`); err != nil {
		return err
	}
	c.api.snap.DeleteDirectory(c.Value("vhost"), c.Value("app"), c.Value("stream"), c.Value("file"))
	return nil
}
