package webapi

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/version"
)

const (
	// keyDownloadRoot 是 downloadFile 允许下载的目录列表（分号分隔）的配置键。
	keyDownloadRoot = "api.downloadRoot"

	// keyHookEnable 和 keyHookHTTPAccess 决定文件访问是否交给 Hook 判断。
	keyHookEnable     = "hook.enable"
	keyHookHTTPAccess = "hook.on_http_access"

	// restartDelay 是 restartServer 回完响应后等多久才真正重启。
	restartDelay = time.Second

	// restartScriptName 是 Windows 下重启脚本的文件名，写在当前工作目录。
	restartScriptName = "RestartServer.cmd"

	msgRestartUnix    = "MediaServer will reboot in on 1 second"
	msgRestartWindows = "服务器将在一秒后自动重启"
	msgRestartFailed  = "创建重启脚本文件失败"

	msgParentDir     = "You can not access parent directory"
	msgOutsideRoot   = "You can not download files outside the root directory"
	msgNoAccessEvent = "None http access event listener"
)

// protectedConfigKeys 是 setServerConfig 不允许修改的配置：可执行文件路径和下载根目录改了会越权读写文件。
var protectedConfigKeys = []string{"ffmpeg.bin", "ffmpeg.snap", keyDownloadRoot}

// fillExePaths 补齐可执行文件路径和所在目录：调用方没给就取当前进程的。
func fillExePaths(o *Options) error {
	if o.ExePath == "" {
		p, err := os.Executable()
		if err != nil {
			return fmt.Errorf("webapi: 取可执行文件路径失败: %w", err)
		}
		o.ExePath = p
	}
	if o.ExeDir == "" {
		o.ExeDir = filepath.Dir(o.ExePath)
	}
	o.ExeDir = filepath.ToSlash(o.ExeDir)
	return nil
}

// version 回复版本信息，三个字段取自构建信息，和官方版镜像一致。
func (c *call) version() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	c.val["data"] = map[string]any{
		"buildTime":  version.BuildTime,
		"branchName": version.Branch,
		"commitHash": version.CommitHash,
	}
	return nil
}

// getStatistic 回复 16 个对象计数。
func (c *call) getStatistic() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	data := map[string]any{}
	for k, v := range c.api.opts.Stats.Snapshot() {
		data[k] = v
	}
	c.val["data"] = data
	return nil
}

// threadsLoad 返回回复负载统计的处理函数：每个协程分组一项，没有分组时不输出 data（官方版没有线程时也是如此）。
func (a *API) threadsLoad(pool func() []map[string]any) func(c *call) error {
	return func(c *call) error {
		if err := c.checkSecret(); err != nil {
			return err
		}
		if data := pool(); len(data) > 0 {
			c.val["data"] = data
		}
		return nil
	}
}

// eventLoad 和 workLoad 取两组负载统计；对应的池没有传入时按空处理。
func (a *API) eventLoad() []map[string]any {
	if a.opts.EventPool == nil {
		return nil
	}
	return a.opts.EventPool.Data()
}

// workLoad 取工作协程组的负载统计。
func (a *API) workLoad() []map[string]any {
	if a.opts.WorkPool == nil {
		return nil
	}
	return a.opts.WorkPool.Data()
}

// getServerConfig 回复全部配置（不含密钥），data 是只有一个元素的数组，值全是字符串。
func (c *call) getServerConfig() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	obj := map[string]any{}
	for k, v := range c.api.cfg.Snapshot().All() {
		if k != config.KeySecret {
			obj[k] = v
		}
	}
	c.val["data"] = []any{obj}
	return nil
}

// setServerConfig 按请求参数修改已存在的配置项：未知的键、受保护的键、值没变的键都跳过，
// 有变化就写回 config.ini；写回失败只记日志，和官方版一样不影响响应。changed 是实际修改的个数。
func (c *call) setServerConfig() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	skip := func(key string) bool { return slices.Contains(protectedConfigKeys, key) }
	updates := c.args.pairs()
	if _, ok := updates[keyCharSet]; ok {
		// 官方版在更新前就设置了响应头，当前请求仍用旧字符集，下一次请求才用新值。
		c.setHeader("Content-Type", jsonContentType+"; charset="+c.api.cfg.Snapshot().Get(keyCharSet))
	}
	changed, err := c.api.cfg.Update(updates, skip, c.api.opts.ConfigPath)
	if err != nil {
		slog.Warn("setServerConfig 写回配置文件失败", "err", err)
	}
	c.val["changed"] = changed
	return nil
}

// getApiList 回复全部接口路径；/index/ 也是同样的响应。
func (c *call) getAPIList() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	list := make([]any, len(c.api.paths))
	for i, p := range c.api.paths {
		list[i] = p
	}
	c.val["data"] = list
	return nil
}

// restartServer 回复后延迟一秒调用入口给的重启函数。
// Windows 下和官方版一样先写重启脚本再执行，写不出来回 -1；其他系统直接重启。
func (c *call) restartServer() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	msg := msgRestartUnix
	if runtime.GOOS == "windows" {
		if err := os.WriteFile(restartScriptName, []byte(restartScript(c.api.opts.ExePath)), 0o644); err != nil { //nolint:gosec // 脚本需要能被 cmd 读取
			slog.Warn("创建重启脚本失败", "err", err)
			c.val["msg"] = msgRestartFailed
			c.val["code"] = codeOtherFailed
			return nil
		}
		msg = msgRestartWindows
	}
	c.val["msg"] = msg
	if restart := c.api.opts.Restart; restart != nil {
		time.AfterFunc(restartDelay, restart)
	}
	return nil
}

// restartScript 生成 Windows 重启脚本：先强杀同名进程，再启动可执行文件，最后删除脚本自己。
func restartScript(exePath string) string {
	exe := filepath.Base(filepath.FromSlash(exePath))
	return "@echo off\ntaskkill /f /im " + exe + "\nstart \"\" \"" + exePath + "\"\ndel %0"
}

// downloadBin 把可执行文件本身作为响应下载。
func (c *call) downloadBin() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	c.sendFile(fileReply{path: c.api.opts.ExePath})
	return nil
}

// downloadRoots 把配置里分号分隔的下载根目录整理成以「/」结尾的列表：
// 以点开头的相对路径按可执行文件所在目录展开，其余原样使用，和官方版一致。
func downloadRoots(setting, exeDir string) []string {
	var roots []string
	for item := range strings.SplitSeq(setting, ";") {
		if item == "" {
			continue
		}
		root := item
		if root[0] == '.' {
			root = path.Join(exeDir, root)
		}
		if !strings.HasSuffix(root, "/") {
			root += "/"
		}
		roots = append(roots, root)
	}
	return roots
}

// downloadFile 下载 api.downloadRoot 下的文件。顺序和官方版一致：
// 先查 file_path 参数，再拒绝含「..」或不在根目录下的路径（回 401 纯文本），最后才做鉴权。
func (c *call) downloadFile() error {
	if err := c.require(`"file_path"`); err != nil {
		return err
	}
	filePath := c.Value("file_path")
	if strings.Contains(filePath, "..") {
		c.replyText(http.StatusUnauthorized, msgParentDir)
		return nil
	}
	roots := downloadRoots(c.api.cfg.Snapshot().Get(keyDownloadRoot), c.api.opts.ExeDir)
	if !slices.ContainsFunc(roots, func(root string) bool { return strings.HasPrefix(filePath, root) }) {
		c.replyText(http.StatusUnauthorized, msgOutsideRoot)
		return nil
	}
	if c.checkSecret() != nil && !c.fileAccessAllowed(filePath) {
		return nil
	}
	c.sendFile(fileReply{path: filePath, extra: c.saveNameHeader()})
	return nil
}

// fileAccessAllowed 处理密钥没通过时的文件访问判断：官方版此时把请求交给 on_http_access 监听者。
// 这一步和接口鉴权一样在下一轮事件循环里执行，客户端地址（白名单判断和回调请求体里的 ip）一律取连接地址，不看转发头。
// 开了 Hook（总开关打开且配了 on_http_access）就回调外部服务，只看它回的 err 字段，缓存相关的字段这里不用；
// 否则默认监听者只按 IP 白名单放行。没有 Hook 客户端却又开了 Hook 时按「没有监听者」回 401。
// 不放行时已经回复了 401，返回 false。
func (c *call) fileAccessAllowed(filePath string) bool {
	snap := c.api.cfg.Snapshot()
	if snap.Bool(keyHookEnable) && snap.Get(keyHookHTTPAccess) != "" {
		if c.api.opts.Hooks == nil {
			c.replyText(http.StatusUnauthorized, msgNoAccessEvent)
			return false
		}
		_, rawQuery, _ := strings.Cut(c.r.RequestURI, "?")
		res := c.api.opts.Hooks.HTTPAccess(c.r.Context(), hook.AccessRequest{
			Session: hook.Session{IP: httpx.ConnIP(c.r.Request), Port: httpx.PeerPort(c.r.Request), ID: c.api.hs.SessionID(c.r.Request)},
			Path:    c.r.Path, FilePath: filePath, Params: rawQuery, Headers: httpx.HeaderMap(c.r.Request),
		})
		if res.Err != "" {
			c.replyText(http.StatusUnauthorized, res.Err)
			return false
		}
		return true
	}
	if !c.api.hs.ConnAllowed(c.r.Request) {
		c.replyText(http.StatusUnauthorized, msgIPNotAllowed)
		return false
	}
	return true
}

// saveNameHeader 根据 save_name 参数生成 Content-Disposition 头：去掉控制字符、转义双引号，处理后为空就不加头。
func (c *call) saveNameHeader() []httpx.Header {
	var sb strings.Builder
	for _, b := range []byte(c.Value("save_name")) {
		if b < 0x20 || b == 0x7f {
			continue
		}
		if b == '"' {
			sb.WriteByte('\\')
		}
		sb.WriteByte(b)
	}
	if sb.Len() == 0 {
		return nil
	}
	return []httpx.Header{{Name: "Content-Disposition", Value: "attachment;filename=\"" + sb.String() + "\""}}
}
