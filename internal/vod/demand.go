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
		root := httpfile.AbsolutePath("", opt.Protocol.MP4SavePath, exeDir)
		file, err := openDemandFile(root, info.MediaTuple, snap.Bool("general.enableVhost"))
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

// openDemandFile 从配置的根目录逐层打开虚拟主机和应用，防止请求里的目录名或链接指向其他录像。
// 最多打开两层子目录，核对目录项与已打开的句柄，文件本身仍由应用目录限制访问范围。
func openDemandFile(root string, tuple media.MediaTuple, enableVhost bool) (*os.File, error) {
	dir, err := os.OpenRoot(filepath.FromSlash(root))
	if err != nil {
		return nil, err
	}
	defer dir.Close() // 尽力清理：文件句柄不依赖根目录
	parts := []string{tuple.App}
	if enableVhost {
		parts = []string{tuple.Vhost, tuple.App}
	}
	for _, name := range parts {
		if name == "." || !filepath.IsLocal(name) || strings.ContainsAny(name, `/\`) {
			return nil, os.ErrInvalid
		}
		child, err := dir.OpenRoot(name)
		if err != nil {
			return nil, err
		}
		defer child.Close() // 尽力清理：最多两个目录句柄，返回文件后一起释放
		entry, err := dir.Lstat(name)
		if err != nil {
			return nil, err
		}
		opened, err := child.Stat(".")
		if err != nil {
			return nil, err
		}
		if !entry.IsDir() || !os.SameFile(entry, opened) {
			return nil, os.ErrInvalid
		}
		dir = child
	}
	return dir.OpenFile(filepath.FromSlash(tuple.Stream), os.O_RDWR, 0)
}
