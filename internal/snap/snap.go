// Package snap 实现 getSnap 的截图缓存目录、占位文件、FFmpeg 截图和结果选择，以及 deleteSnapDirectory 的目录清理。
package snap

import (
	"crypto/md5" //nolint:gosec // 截图目录用地址的 md5 命名，和官方版保持一致，不是安全用途
	"encoding/hex"
	"errors"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/ffmpeg"
	"github.com/gowvp/go-zlmediakit/internal/httpfile"
)

// 截图用到的配置项。
const (
	keySnapRoot    = "api.snapRoot"
	keyDefaultSnap = "api.defaultSnap"
	keyFFmpegBin   = "ffmpeg.bin"
	keyFFmpegSnap  = "ffmpeg.snap"
	keyFFmpegLog   = "ffmpeg.log"
)

// 截图文件和响应相关的固定值。
const (
	// scheduleTimeoutMsg 是排队时间已经超过 timeout_sec、没法再启动 FFmpeg 时的提示，和官方版一致。
	scheduleTimeoutMsg = "wait work poller schedule snap task timeout"
	// snapExt 是截图文件的扩展名，缓存目录里只认这个扩展名的文件；FFmpeg 先写成 .jpeg.tmp，成功后再改名。
	snapExt = ".jpeg"
	tmpExt  = ".tmp"
	// textName 是纯文本响应用来决定 Content-Type 的文件名（text/plain）。
	textName = "snap.txt"
	// dirPerm 和 filePerm 是创建截图目录和占位文件的权限，和官方版按默认 umask 创建出来的一致。
	dirPerm  = 0o755
	filePerm = 0o644
	// maxTimeoutMs 是 FFmpeg 超时毫秒数的上限，再大换算成纳秒会溢出 time.Duration。
	maxTimeoutMs = math.MaxInt64 / int64(time.Millisecond)
)

// RunFunc 是执行一条外部命令的函数：线上用 ffmpeg.Run，单元测试注入假的。
type RunFunc func(ffmpeg.RunOptions) (ffmpeg.RunResult, error)

// Response 是 getSnap 最终要回给客户端的内容：要么是一个文件，要么是一段纯文本。
type Response struct {
	// Path 是要发送的文件路径；回纯文本时为空；没配默认截图又截图失败时也是空（发送时会得到 404 页面）。
	Path string
	// TypeName 只用来按扩展名决定 Content-Type，内容不会被读取。
	TypeName string
	// Text 非 nil 时回这段纯文本，不看 Path。
	Text []byte
}

// settings 是一次请求用到的配置快照：每次请求都重新读，配置热更新后下一次请求就生效。
type settings struct {
	snapRoot    string
	defaultSnap string
	ffmpegBin   string
	ffmpegSnap  string
	ffmpegLog   string
}

// Service 提供 getSnap 与 deleteSnapDirectory 的能力。
type Service struct {
	cfg    func() *config.Snapshot
	exeDir string
	run    RunFunc
	now    func() time.Time

	mu          sync.Mutex  // 保护「扫描缓存目录、改名过期截图、创建占位文件」这一段，免得并发请求重复启动 FFmpeg
	successOnce atomic.Bool // 这个进程里是否回过一次真正的截图；官方版据此判断「配置没错」，决定失败时回默认图还是文本
}

// New 创建截图服务。cfg 每次请求都会取最新配置；exeDir 是可执行文件所在目录，配置里以 . 开头的路径相对它展开；
// run 为 nil 时用真实的 ffmpeg.Run。
func New(cfg *config.Config, exeDir string, run RunFunc) *Service {
	if run == nil {
		run = ffmpeg.Run
	}
	return &Service{cfg: cfg.Snapshot, exeDir: filepath.ToSlash(exeDir), run: run, now: time.Now}
}

// Snap 完成一次 getSnap：缓存里有没过期的截图就直接用；否则占位、启动 FFmpeg 截图、收尾，
// 最后按结果决定回什么。timeoutSec 是整个请求的时间预算（从进入这里算起，包括排队），expireSec 是缓存有效期（秒）。
func (s *Service) Snap(url string, timeoutSec float64, expireSec int) Response {
	started := s.now()
	st := s.current()
	dir := httpfile.AbsolutePath(md5Hex(url), st.snapRoot, s.exeDir) + "/"
	newSnap := dir + strconv.FormatInt(started.Unix(), 10) + snapExt
	if path, hit := s.claimCache(dir, expireSec, newSnap, started); hit {
		return s.respond(path, "", st)
	}
	errMsg := s.capture(st, url, newSnap, timeoutSec, started)
	return s.respond(newSnap, errMsg, st)
}

// claimCache 扫描这个地址的缓存目录：找到没过期的截图（哪怕是 0 字节的占位文件）就返回它的路径；
// 过期的截图改名成这次的文件名，截图失败时还能回这张旧图；一张都没有就创建 0 字节的占位文件，
// 既建好目录，也让截图期间的重复请求直接命中占位文件，不会再启动 FFmpeg。
func (s *Service) claimCache(dir string, expireSec int, newSnap string, now time.Time) (path string, hit bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	haveOld := false
	for _, p := range listSnaps(dir) {
		if snapTime(dir, p)+int64(expireSec) >= now.Unix() {
			return p, true
		}
		if err := os.Rename(p, newSnap); err != nil {
			slog.Warn("过期截图改名失败", "from", p, "to", newSnap, "err", err)
		}
		haveOld = true
	}
	if !haveOld {
		reservePlaceholder(dir, newSnap)
	}
	return "", false
}

// capture 启动 FFmpeg 把 url 截成 newSnap，返回要带给响应的错误文字。成功时临时文件改名为正式截图；
// 失败时删掉临时文件，newSnap 保持原样（可能是 0 字节占位，也可能是改名过来的旧图）。
func (s *Service) capture(st settings, url, newSnap string, timeoutSec float64, started time.Time) string {
	tmp := newSnap + tmpExt
	elapsedMs := float64(s.now().Sub(started).Milliseconds())
	if elapsedMs > timeoutSec*1000 {
		return scheduleTimeoutMsg // 排队太久，来不及启动了
	}
	logBase := s.absPath(st.ffmpegLog)
	remainMs := min(timeoutSec*1000-elapsedMs, float64(maxTimeoutMs)) // 先在浮点里限上限，免得转整数时溢出
	res, err := s.run(ffmpeg.RunOptions{
		CmdLine: ffmpeg.FormatSnapCmd(st.ffmpegSnap, s.absPath(st.ffmpegBin), url, tmp),
		LogBase: logBase,
		Timeout: time.Duration(int64(remainMs)) * time.Millisecond,
	})
	if err != nil {
		slog.Error("执行 FFmpeg 截图失败", "err", err)
	}
	if err == nil && res.ExitCode == 0 && fileSize(tmp) > 0 {
		replaceFile(tmp, newSnap)
		return ""
	}
	removeFile(tmp)
	return loadText(logBase)
}

// respond 按官方版 responseSnap 的规则决定回什么：路径上有内容就回这张截图；
// 否则带着错误文字、并且从没成功过（或没配默认截图）时回这段文字；其余都回默认截图。
func (s *Service) respond(path, errMsg string, st settings) Response {
	if fileSize(path) > 0 {
		s.successOnce.Store(true)
		return Response{Path: path, TypeName: snapExt}
	}
	if errMsg != "" && (!s.successOnce.Load() || st.defaultSnap == "") {
		return Response{TypeName: textName, Text: []byte(errMsg)}
	}
	def := s.absPath(st.defaultSnap)
	return Response{Path: def, TypeName: def}
}

// DeleteDirectory 删除 vhost/app/stream/file 拼出的截图路径（文件或整个目录），并向上清理变空的父目录，
// 行为对齐官方 deleteSnapDirectory：路径里的 .. 不能跳出截图根目录；目标不存在、删除失败都不报错（官方版不看返回值）。
func (s *Service) DeleteDirectory(vhost, app, stream, file string) {
	st := s.current()
	rel := strings.Join([]string{vhost, app, stream, file}, "/")
	deletePath(httpfile.AbsolutePath(rel, st.snapRoot, s.exeDir))
}

// current 读取当前配置里和截图有关的项。
func (s *Service) current() settings {
	snap := s.cfg()
	return settings{
		snapRoot:    snap.Get(keySnapRoot),
		defaultSnap: snap.Get(keyDefaultSnap),
		ffmpegBin:   snap.Get(keyFFmpegBin),
		ffmpegSnap:  snap.Get(keyFFmpegSnap),
		ffmpegLog:   snap.Get(keyFFmpegLog),
	}
}

// absPath 把配置里的路径展开成绝对路径（以 . 开头的相对可执行文件所在目录），空串保持为空，对齐官方 File::absolutePath("", cfg)。
func (s *Service) absPath(p string) string {
	if p == "" {
		return ""
	}
	return httpfile.AbsolutePath("", p, s.exeDir)
}

// md5Hex 返回字符串 md5 的十六进制，截图缓存目录就用请求地址的 md5 命名。
func md5Hex(s string) string {
	sum := md5.Sum([]byte(s)) //nolint:gosec // 与官方版目录命名一致
	return hex.EncodeToString(sum[:])
}

// listSnaps 列出缓存目录下扩展名是 .jpeg 的文件（不含子目录）的完整路径，按文件名排序；目录不存在返回空。
func listSnaps(dir string) []string {
	entries, err := os.ReadDir(filepath.FromSlash(dir))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), snapExt) {
			out = append(out, dir+e.Name())
		}
	}
	return out
}

// snapTime 取出截图文件名里的时间戳（秒）：文件名里第一个 ".jpeg" 之前的部分按 atoll 的规则读成整数，读不出来是 0。
func snapTime(dir, path string) int64 {
	stamp, _, _ := strings.Cut(strings.TrimPrefix(path, dir), snapExt)
	return config.Int64(stamp)
}

// reservePlaceholder 创建 0 字节的占位文件（同时建好目录）；失败只记日志，后面截图失败时自然会回默认图。
func reservePlaceholder(dir, newSnap string) {
	if err := os.MkdirAll(filepath.FromSlash(dir), dirPerm); err != nil {
		slog.Warn("创建截图目录失败", "dir", dir, "err", err)
		return
	}
	if err := os.WriteFile(filepath.FromSlash(newSnap), nil, filePerm); err != nil {
		slog.Warn("创建截图占位文件失败", "path", newSnap, "err", err)
	}
}

// replaceFile 用 from 替换 to：先删掉 to 再改名，对齐官方的「删旧文件、临时文件改名」。
func replaceFile(from, to string) {
	removeFile(to)
	if err := os.Rename(filepath.FromSlash(from), filepath.FromSlash(to)); err != nil {
		slog.Warn("截图临时文件改名失败", "from", from, "to", to, "err", err)
	}
}

// removeFile 删除文件，文件本来就不在不算错误。
func removeFile(path string) {
	if err := os.Remove(filepath.FromSlash(path)); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("删除截图临时文件失败", "path", path, "err", err)
	}
}

// loadText 读出文件全部内容；没配路径、文件不存在或读失败都返回空串。官方版用它读 ffmpeg.log 配置的路径本身
// （不是带进程号的那个日志文件），所以通常读不到，只有恰好有个同名文件时才会把它的内容当作错误文字。
func loadText(path string) string {
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil {
		return ""
	}
	return string(data)
}

// fileSize 返回普通文件的大小，不存在或不是普通文件时返回 0。
func fileSize(path string) int64 {
	fi, err := os.Stat(filepath.FromSlash(path))
	if err != nil || !fi.Mode().IsRegular() {
		return 0
	}
	return fi.Size()
}
