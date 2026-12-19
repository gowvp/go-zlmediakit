package record

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// keyMP4SavePath 是 MP4 录像默认保存根目录的配置键。
	keyMP4SavePath = "protocol.mp4_save_path"
	// keyAppName 是录像目录里固定的一层「应用名」的配置键。
	keyAppName = "record.appName"
	// keyEnableVhost 是保存路径里要不要带 vhost 目录的配置键。
	keyEnableVhost = "general.enableVhost"
)

// AbsolutePathFunc 把相对路径接在根目录后面得到绝对路径，规则和官方 File::absolutePath 一致
// （相对根目录以可执行文件所在目录为基准，不允许越出根目录）。由入口传入，这里不重复实现。
type AbsolutePathFunc func(rel, root string) string

// MP4Dir 返回一路流的 MP4 录像目录，以 / 结尾：<根目录>/[<vhost>/]<record.appName>/<app>/<stream>/。
// customRoot 不为空时用它做根目录，否则用 protocol.mp4_save_path。录制和 deleteRecordDirectory 共用这一个函数，
// 保证两边指向同一个目录。
func MP4Dir(snap *config.Snapshot, abs AbsolutePathFunc, tuple media.MediaTuple, customRoot string) string {
	return abs(mp4RelativeDir(snap, tuple), mp4Root(snap, customRoot))
}

// mp4RelativeDir 保留服务配置与流名的原始分段，删除前能逐段验证。
func mp4RelativeDir(snap *config.Snapshot, tuple media.MediaTuple) string {
	rel := snap.Get(keyAppName) + "/" + tuple.App + "/" + tuple.Stream + "/"
	if snap.Bool(keyEnableVhost) {
		rel = tuple.Vhost + "/" + rel
	}
	return rel
}

// mp4Root 接口指定的目录优先，否则按当前配置决定录像根目录。
func mp4Root(snap *config.Snapshot, customRoot string) string {
	if customRoot == "" {
		customRoot = snap.Get(keyMP4SavePath)
	}
	return customRoot
}

// DeleteRecording 回显官方格式的目录或文件名，实际操作用根目录句柄，避免上级路径和符号链接指向别的流。
func (e *Env) DeleteRecording(tuple media.MediaTuple, custom, period, name string, active bool) (string, int) {
	snap := e.Config.Snapshot()
	stream := strings.TrimSuffix(mp4RelativeDir(snap, tuple), "/")
	root := mp4Root(snap, custom)
	period = strings.Trim(period, "/")
	path := e.AbsolutePath(stream+"/", root)
	if period != "" {
		path += period + "/"
	}
	path += name
	if !validRecordPath(stream) || period != "" && !validRecordPath(period) || name != "" && !validRecordPath(name) {
		return path, -1
	}
	base, err := os.OpenRoot(filepath.FromSlash(e.AbsolutePath("", root)))
	if err != nil {
		return path, -1
	}
	defer func() {
		_ = base.Close() // 尽力清理：删除已经完成，释放根目录句柄
	}()
	if err := deleteRecording(base, stream, period, name, active); err != nil {
		return path, -1
	}
	return path, 0
}

// validRecordPath 只允许根目录之下的非空相对路径，各系统都拒绝反斜线和上级路径。
func validRecordPath(s string) bool {
	return s != "." && fs.ValidPath(s) && !strings.Contains(s, "\\") && filepath.IsLocal(s)
}

// deleteRecording 按目录层级逐个打开句柄，删除和回收空目录都相对上一级句柄进行。
// 逐层核对目录身份，时间和持有的句柄数量都与路径深度成正比。
func deleteRecording(base *os.Root, stream, period, name string, active bool) error {
	part, rest, more := strings.Cut(stream, "/")
	dir, err := base.OpenRoot(part)
	if err != nil {
		return err
	}
	defer func() {
		_ = dir.Close() // 尽力清理：释放这一层的目录句柄
	}()
	if !sameDirectory(base, part, dir) {
		return fs.ErrInvalid
	}
	switch {
	case more:
		err = deleteRecording(dir, rest, period, name, active)
	case active && name == "":
		err = deleteVisibleFiles(dir, period)
	case period == "" && name == "":
		return base.RemoveAll(part)
	default:
		target := filepath.Join(period, name)
		if _, err = dir.Lstat(target); err == nil {
			err = dir.RemoveAll(target)
		}
	}
	if err == nil && name == "" && sameDirectory(base, part, dir) {
		_ = base.Remove(part) // 尽力清理：只移除已经变空的目录，保留其他录像
	}
	return err
}

// sameDirectory 核对目录项与已打开的句柄，既拒绝同根软链，也不使用打开期间被替换的目录。
func sameDirectory(parent *os.Root, name string, dir *os.Root) bool {
	entry, err := parent.Lstat(name)
	if err != nil || !entry.IsDir() || entry.Mode()&os.ModeSymlink != 0 {
		return false
	}
	opened, err := dir.Stat(".")
	return err == nil && os.SameFile(entry, opened)
}

// deleteVisibleFiles 在录制期间只清理已完成的文件，跳过隐藏的临时文件，遍历成本与目录项总数成正比。
func deleteVisibleFiles(dir *os.Root, target string) error {
	if target == "" {
		target = "."
	}
	return fs.WalkDir(dir.FS(), filepath.ToSlash(target), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		return dir.Remove(filepath.FromSlash(path))
	})
}
