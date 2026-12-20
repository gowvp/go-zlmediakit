package httpfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// errOutsideRoot 表示请求路径解析后跑到了网站根目录之外；官方版在这种情况下直接断开连接。
var errOutsideRoot = errors.New("httpfile: 访问了网站根目录之外的文件")

// errBadVirtualURL 表示请求路径比虚拟目录名还短（官方版截取子串越界后断开连接）。
var errBadVirtualURL = errors.New("httpfile: 虚拟目录后的路径无效")

// parentDir 返回上一级目录，结果以 / 结尾；已经没有 / 时返回空串。
func parentDir(p string) string {
	p = strings.TrimSuffix(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i+1]
	}
	return p
}

// AbsolutePath 把 p 接在目录 root 后面得到绝对路径，不允许越出 root；root 以 . 开头时相对 exeDir（可执行文件所在目录）展开。
// 规则和官方 File::absolutePath 一致，HLS 用它确定保存路径。
func AbsolutePath(p, root, exeDir string) string {
	return absolutePath(p, root, strings.TrimSuffix(exeDir, "/")+"/", false)
}

// absolutePath 把 p 接在目录 current 后面得到绝对路径，规则和官方版一致：
// current 以 . 开头时先相对 exeDir 展开；p 里的 . 和空段忽略；.. 回到上一级，
// 不允许越出 current 时（canParent 为假）一碰到越界的 .. 就直接返回 current 本身（带结尾的 /）；
// p 不以 / 结尾时结果也不带结尾的 /。exeDir 要以 / 结尾。
func absolutePath(p, current, exeDir string, canParent bool) string {
	switch {
	case current == "":
		current = exeDir
	case current[0] == '.':
		current = absolutePath(current, exeDir, exeDir, true)
	}
	if p == "" {
		return current
	}
	if !strings.HasSuffix(current, "/") {
		current += "/"
	}
	root := current
	for dir := range strings.SplitSeq(p, "/") {
		if dir == "" || dir == "." {
			continue
		}
		if dir == ".." {
			if !canParent && len(current) <= len(root) {
				return root
			}
			current = parentDir(current)
			continue
		}
		current += dir + "/"
	}
	if !strings.HasSuffix(p, "/") && strings.HasSuffix(current, "/") {
		current = current[:len(current)-1]
	}
	return current
}

// isDir 判断路径是不是目录（符号链接按指向的目标判断）。
func isDir(p string) bool {
	fi, err := os.Stat(filepath.FromSlash(p))
	return err == nil && fi.IsDir()
}

// fileSize 返回文件大小；打不开返回 0。
func fileSize(p string) int64 {
	fi, err := os.Stat(filepath.FromSlash(p))
	if err != nil {
		return 0
	}
	return fi.Size()
}

// scanDir 列出目录下的直接子项（不含 . 开头的隐藏项），每项给出完整路径；目录打不开时返回空。
func scanDir(dir string) []string {
	entries, err := os.ReadDir(filepath.FromSlash(strings.TrimSuffix(dir, "/")))
	if err != nil {
		return nil
	}
	base := strings.TrimSuffix(dir, "/")
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		out = append(out, base+"/"+e.Name())
	}
	return out
}

// target 是一次请求解析出的磁盘位置。
type target struct {
	filePath string          // 磁盘上的绝对路径
	urlPath  string          // 规范化后的请求路径，Hook、Cookie 作用域和目录页标题都用它
	info     media.MediaInfo // 请求地址解析出的流标识；HLS 请求里协议已改成 hls、流名已去掉 /hls.m3u8
	dash     bool            // 是否读取同一 fMP4 流的 DASH 清单。
	hls      bool            // 是不是播放 HLS 的请求（以 /hls.m3u8 结尾，且接了 HLS 服务）
}

// resolve 按虚拟目录、网站根目录和虚拟主机规则把请求路径映射到磁盘路径。
// app 是请求地址第一段（未解码），vhost 在关闭虚拟主机时不参与。
// 解析结果跑出网站根目录或虚拟目录后面没有路径时返回错误，调用方应当断开连接。
func (h *Handler) resolve(urlPath, app, vhost string) (target, error) {
	return h.resolveIn(urlPath, app, vhost, "")
}

// resolveIn 和 resolve 一样，但 rootOverride 不为空时用它代替 http.rootPath 做网站根目录（虚拟目录仍然优先）。
// HLS 播放会话靠它把切片请求指到 HLS 的保存目录。
func (h *Handler) resolveIn(urlPath, app, vhost, rootOverride string) (target, error) {
	snap := h.cfg.Snapshot()
	root, rel, virtualApp := snap.Get("http.rootPath"), urlPath, ""
	if rootOverride != "" {
		root = rootOverride
	}
	if p, ok := h.virtualPaths().Get(app); ok {
		if len(urlPath) < 1+len(app) {
			return target{}, errBadVirtualURL
		}
		root, rel, virtualApp = p, urlPath[1+len(app):], app+"/"
	}
	rel = strings.ReplaceAll(rel, "\\", "/")
	rootTail := "/"
	if snap.Bool("general.enableVhost") {
		rel, rootTail = vhost+rel, vhost+"/"
	}
	full := absolutePath(rel, root, h.exeDir, false)
	httpRoot := absolutePath(rootTail, root, h.exeDir, false)
	if !strings.HasPrefix(full, httpRoot) {
		return target{}, errOutsideRoot
	}
	return target{filePath: full, urlPath: "/" + virtualApp + full[len(httpRoot):]}, nil
}
