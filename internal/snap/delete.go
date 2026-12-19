package snap

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// deletePath 删除文件或整个目录，删除成功后把变空的上级目录一路向上删掉，对齐官方 File::delete_file(path, true)：
// 目标不存在时什么都不做（也不向上清理）；删除失败只记日志，调用方不会看到错误，接口照样回成功。
// 和官方版的一处差别：官方版遇到符号链接目录会钻进去删目标里的内容，这里只删链接本身，见 docs/deviations.md。
func deletePath(path string) {
	local := filepath.FromSlash(strings.TrimSuffix(path, "/"))
	if _, err := os.Lstat(local); errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err := os.RemoveAll(local); err != nil {
		slog.Warn("删除截图路径失败", "path", path, "err", err)
		return
	}
	removeEmptyParents(parentDir(path))
}

// removeEmptyParents 从 dir 开始向上删除空目录，遇到非空目录、不是目录或删除失败就停止，
// 所以截图根目录在里面没有任何截图时也会被一起删掉（官方版的行为）。
func removeEmptyParents(dir string) {
	for isEmptyDir(dir) {
		if err := os.Remove(filepath.FromSlash(strings.TrimSuffix(dir, "/"))); err != nil {
			slog.Warn("删除空目录失败", "dir", dir, "err", err)
			return
		}
		dir = parentDir(dir)
	}
}

// isEmptyDir 判断 dir 是不是一个没有任何内容（包括隐藏文件）的目录；不存在或读不了按「不是」处理。
func isEmptyDir(dir string) bool {
	entries, err := os.ReadDir(filepath.FromSlash(strings.TrimSuffix(dir, "/")))
	return err == nil && len(entries) == 0
}

// parentDir 返回上一级目录（结果以 / 结尾），对齐官方 File::parentDir：路径末尾的 / 先去掉；
// 里面已经没有 / 时原样返回。
func parentDir(p string) string {
	p = strings.TrimSuffix(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i+1]
	}
	return p
}
