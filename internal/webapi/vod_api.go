package webapi

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/record"
	"github.com/gowvp/go-zlmediakit/internal/vod"
)

// registerVODAPIs 登记文件点播和检索入口，两个控制请求按路由绑定参数名。
func (a *API) registerVODAPIs() {
	a.register("/index/api/loadMP4File", a.loadMP4File)
	a.register("/index/api/getMP4RecordFile", a.getMP4RecordFile)
	a.register("/index/api/seekRecordStamp", func(c *call) error { return c.controlVOD("stamp") })
	a.register("/index/api/setRecordSpeed", func(c *call) error { return c.controlVOD("speed") })
}

// vodTuple 从已验证的参数中读取流名，检索和播放使用同一套目录分段。
func (c *call) vodTuple() media.MediaTuple {
	return media.MediaTuple{Vhost: c.Value("vhost"), App: c.Value("app"), Stream: c.Value("stream")}
}

// loadMP4File 加载前先校验密钥，协议开关允许请求覆盖，点播始终开启无人观看自动关闭。
func (a *API) loadMP4File(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"vhost", "app", "stream", "file_path"`); err != nil {
		return err
	}
	snap := a.cfg.Snapshot()
	opt := vod.Options{
		MediaTuple: c.vodTuple(), Path: c.Value("file_path"),
		SampleMS: snap.Uint32("record.sampleMS"),
		Repeat:   snap.Bool("record.fileRepeat") || config.Bool(c.Value("file_repeat")),
		SeekMS:   config.Uint32(c.Value("seek_ms")), Speed: config.Float32(c.Value("speed")),
		Protocol: vod.Protocol(snap),
	}
	opt.Protocol.Load(c.args.pairs())
	opt.Protocol.AutoClose = true
	duration, err := a.opts.LoadMP4(opt)
	if err != nil {
		return &apiError{code: codeException, msg: err.Error()}
	}
	c.val["data"] = map[string]any{"duration_ms": duration}
	return nil
}

// controlVOD 在找到指定协议的源之后再转换参数，保留找不到流与操作失败的不同返回码。
func (c *call) controlVOD(field string) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsMediaSpaced + `, "` + field + `"`); err != nil {
		return err
	}
	src, err := c.findStream(true)
	if err != nil {
		return err
	}
	var ok bool
	msg := "set failed"
	if field == "stamp" {
		msg = "seek failed"
		ok = src.Seek(config.Uint32(c.Value(field)))
	} else {
		ok = src.SetSpeed(config.Float32(c.Value(field)))
	}
	if ok {
		c.val["result"], c.val["msg"] = 0, "success"
	} else {
		c.val["code"], c.val["result"], c.val["msg"] = codeOtherFailed, -1, msg
	}
	return nil
}

// getMP4RecordFile 按官方规则用日期长度区分文件和目录，目录不存在时仍回显实际扫描路径。
func (a *API) getMP4RecordFile(c *call) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"vhost", "app", "stream"`); err != nil {
		return err
	}
	root := record.MP4Dir(a.cfg.Snapshot(), a.recordPath, c.vodTuple(), c.Value("customized_path"))
	period := c.Value("period")
	files := len(period) == len("2006-01-02")
	if files {
		root += period + "/"
	}
	c.val["data"] = map[string]any{"rootPath": root, "paths": scanRecordDir(root, period, files)}
	return nil
}

// scanRecordDir 只扫描当前一层，耗时 O(n)，保留文件系统的枚举顺序。
func scanRecordDir(root, period string, files bool) []string {
	paths := []string{}
	if files && !filepath.IsLocal(period) {
		return paths
	}
	dir, err := os.Open(filepath.FromSlash(root))
	if err != nil {
		if !os.IsNotExist(err) {
			slog.Warn("打开录像目录失败", "err", err)
		}
		return paths
	}
	defer func() { _ = dir.Close() }() // 尽力清理：扫描后关闭目录句柄
	entries, err := dir.ReadDir(-1)
	if err != nil {
		slog.Warn("读取录像目录失败", "err", err)
		return paths
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if files && !e.IsDir() || !files && e.IsDir() && strings.HasPrefix(e.Name(), period) {
			paths = append(paths, e.Name())
		}
	}
	return paths
}
