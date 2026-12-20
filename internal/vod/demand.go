package vod

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/httpfile"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
)

// Demand 在播放鉴权之后尝试加载本地录像，不触发 HLS 或 MP4 再录制。
// 用目录句柄限制访问范围，播放地址里的上级目录和符号链接都不能逃出录像根目录。
func Demand(ctx context.Context, cfg *config.Config, streams *rtmpmedia.Registry, exeDir string) func(media.MediaInfo) bool {
	return func(info media.MediaInfo) bool {
		snap := cfg.Snapshot()
		if info.App != snap.Get("record.appName") || !strings.HasSuffix(strings.ToLower(info.Stream), ".mp4") || !filepath.IsLocal(info.Stream) {
			return false
		}
		if info.Schema != media.SchemaRTMP && info.Schema != media.SchemaRTSP {
			return false
		}
		opt := Options{MediaTuple: info.MediaTuple, Protocol: Protocol(snap), SampleMS: snap.Uint32("record.sampleMS"), Repeat: snap.Bool("record.fileRepeat")}
		opt.Protocol.EnableHLS, opt.Protocol.EnableHLSFMP4 = false, false
		prefix := info.App
		if snap.Bool("general.enableVhost") {
			prefix = info.Vhost + "/" + prefix
		}
		root := httpfile.AbsolutePath(prefix, opt.Protocol.MP4SavePath, exeDir)
		dir, err := os.OpenRoot(filepath.FromSlash(root))
		if err != nil {
			return false
		}
		defer func() { _ = dir.Close() }() // 尽力清理：打开样本后文件独立持有句柄
		file, err := dir.OpenFile(filepath.FromSlash(info.Stream), os.O_RDWR, 0)
		if err != nil {
			return false
		}
		opt.Path = filepath.ToSlash(file.Name())
		m, err := readMovie(file)
		if err == nil {
			_, err = start(ctx, streams, opt, m)
		}
		if err != nil {
			slog.Debug("按需加载录像失败", "err", err)
		}
		return err == nil
	}
}
