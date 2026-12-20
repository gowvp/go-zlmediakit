// Package webapi 实现音视频录制相关的控制与文件管理 WebAPI 接口。
package webapi

import (
	"strconv"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/httpfile"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/record"
)

// registerRecordAPIs 登记全部录像管理路由。
func (a *API) registerRecordAPIs() {
	a.register("/index/api/startRecord", a.startRecord)
	a.register("/index/api/stopRecord", a.stopRecord)
	a.register("/index/api/isRecording", a.isRecording)
	a.register("/index/api/startRecordTask", a.startRecordTask)
	a.register("/index/api/deleteRecordDirectory", a.deleteRecordDirectory)
}

// recordOutput 让三个录制接口使用同一组类型编号，未知类型保留各接口自己的失败响应。
func recordOutput(typ string) media.OutputKind {
	switch typ {
	case "0":
		return media.OutputHLS
	case "1":
		return media.OutputMP4
	case "2":
		return media.OutputHLSFMP4
	case "3":
		return media.OutputFMP4
	case "4":
		return media.OutputTS
	}
	return ""
}

// startRecord 在已鉴权的直播上开启切片、录像或直播容器，找不到流时优先返回无流错误。
func (a *API) startRecord(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"type","vhost","app","stream"`); err != nil {
		return err
	}

	src := a.opts.Media.FindAny(c.Value("vhost"), c.Value("app"), c.Value("stream"))
	if src == nil {
		return notFound("can not find the stream")
	}

	kind := recordOutput(c.Value("type"))
	maxSec, err := strconv.ParseUint(c.Value("max_second"), 10, 64)
	if err != nil {
		maxSec = 0
	}
	customPath := c.Value("customized_path")

	ok := kind != "" && src.SetupRecord(kind, true, customPath, maxSec)
	c.val["result"] = ok
	if ok {
		c.val["code"] = codeSuccess
		c.val["msg"] = "success"
	} else {
		c.val["code"] = codeOtherFailed
		c.val["msg"] = "start record failed"
	}
	return nil
}

// stopRecord 停止指定类型的流录制。
func (a *API) stopRecord(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"type","vhost","app","stream"`); err != nil {
		return err
	}

	src := a.opts.Media.FindAny(c.Value("vhost"), c.Value("app"), c.Value("stream"))
	if src == nil {
		return notFound("can not find the stream")
	}

	kind := recordOutput(c.Value("type"))
	ok := kind != "" && src.SetupRecord(kind, false, "", 0)
	// 原有 HLS 和 MP4 接口对存在的流重复停止始终返回成功。
	if !ok && kind != media.OutputHLS && kind != media.OutputMP4 {
		c.val["result"] = false
		c.val["code"] = codeOtherFailed
		c.val["msg"] = "stop record failed"
		return nil
	}
	c.val["result"] = true
	c.val["code"] = codeSuccess
	c.val["msg"] = "success"
	return nil
}

// isRecording 查询指定流的某种录制状态。
func (a *API) isRecording(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"type","vhost","app","stream"`); err != nil {
		return err
	}

	src := a.opts.Media.FindAny(c.Value("vhost"), c.Value("app"), c.Value("stream"))
	if src == nil {
		return notFound("can not find the stream")
	}

	kind := recordOutput(c.Value("type"))
	c.val["code"] = codeSuccess
	c.val["status"] = kind != "" && src.IsOutputRecording(kind)
	return nil
}

// startRecordTask 开始异步流录像裁剪任务。
func (a *API) startRecordTask(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"vhost", "app", "stream", "path", "back_ms", "forward_ms"`); err != nil {
		return err
	}

	src := a.opts.Media.FindAny(c.Value("vhost"), c.Value("app"), c.Value("stream"))
	if src == nil {
		return notFound("can not find the stream")
	}

	m, err := media.MuxerFromSource(src)
	var path string
	if err == nil {
		env := record.Env{Config: a.cfg, AbsolutePath: a.recordPath}
		path, err = env.StartTask(m, c.Value("path"), config.Int(c.Value("back_ms")), config.Int(c.Value("forward_ms")))
	}
	c.val["data"] = map[string]any{"path": path}
	c.val["code"], c.val["msg"] = codeSuccess, ""
	if err != nil {
		c.val["code"], c.val["msg"] = codeOtherFailed, err.Error()
	}
	return nil
}

// recordPath 按可执行文件所在目录解析录像路径，让回溯和删除使用同一个根目录。
func (a *API) recordPath(rel, root string) string {
	return httpfile.AbsolutePath(rel, root, a.opts.ExeDir)
}

// deleteRecordDirectory 按照指定条件删除录像文件或目录。
func (a *API) deleteRecordDirectory(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"vhost", "app", "stream"`); err != nil {
		return err
	}

	vhost := c.Value("vhost")
	app := c.Value("app")
	stream := c.Value("stream")
	tuple := media.MediaTuple{Vhost: vhost, App: app, Stream: stream}

	src := a.opts.Media.FindAny(vhost, app, stream)
	active := src != nil && src.IsOutputRecording(media.OutputMP4)
	env := record.Env{Config: a.cfg, AbsolutePath: a.recordPath}
	c.val["path"], c.val["code"] = env.DeleteRecording(tuple, c.Value("customized_path"), c.Value("period"), c.Value("name"), active)
	return nil
}
