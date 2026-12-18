// Package httpfile 实现 HTTP 静态文件服务：网站根目录与虚拟目录、目录页、断点续传（Range）、
// 404 页、访问控制（IP 白名单与 on_http_access 鉴权 Cookie），对外效果和官方版 HttpFileManager 一致。
package httpfile

import (
	"net/http"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hls"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpcookie"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// Handler 处理 GET 请求里落到静态文件的那部分，注册在 httpx.StageFile 阶段。创建后可被多个 goroutine 同时使用。
type Handler struct {
	cfg     *config.Config
	hs      *httpx.Server
	cookies *httpcookie.Manager
	hooks   *hook.Client // 为空表示没有 Hook 客户端，等同于 on_http_access 未开启
	exeDir  string       // 可执行文件所在目录，以 / 结尾，相对路径的网站根目录以它为基准
	hls     *hls.Service // 为空表示没有 HLS 输出，/hls.m3u8 结尾的请求按普通文件处理
}

// New 创建处理器并注册到服务核心。cookies 要和 HTTP API 共用同一个管理器，exeDir 是可执行文件所在目录。
func New(hs *httpx.Server, cfg *config.Config, cookies *httpcookie.Manager, hooks *hook.Client, exeDir string) *Handler {
	h := &Handler{cfg: cfg, hs: hs, cookies: cookies, hooks: hooks, exeDir: strings.TrimSuffix(exeDir, "/") + "/"}
	hs.Handle(httpx.StageFile, h.Serve)
	return h
}

// SetHLS 接上 HLS 服务：之后以 /hls.m3u8 结尾的请求按「播放 HLS」处理（on_play 鉴权、Cookie 会话和统计、
// m3u8 直接从内存回复）。要在开始接收请求之前调用。
func (h *Handler) SetHLS(s *hls.Service) { h.hls = s }

// virtualPaths 读当前配置里的虚拟目录表：名字不分大小写，值是磁盘路径。
func (h *Handler) virtualPaths() httpx.Args {
	return httpx.ParseArgs(h.cfg.Snapshot().Get("http.virtualPath"), ";", ",")
}

// Serve 回复文件或目录请求；它总是接手请求（文件不存在时回 404 页）。
// 请求地址解析失败、路径跑出网站根目录时不回任何内容直接断开连接，和官方版一样。
func (h *Handler) Serve(w http.ResponseWriter, r *httpx.Request) bool {
	closeAfter := r.Close && r.ProtoAtLeast(1, 1)
	tg, err := h.locate(r)
	if err != nil {
		h.hs.Drop(w, r.Request)
		return true
	}
	rep := h.reply(r, tg)
	rep.Close = closeAfter
	h.hs.Respond(w, r.Request, rep)
	return true
}

// locate 解析请求对应的磁盘位置：地址按 http://Host/原始请求目标 解析出应用名和虚拟主机，再做路径映射。
func (h *Handler) locate(r *httpx.Request) (target, error) {
	info, err := media.ParseMediaInfo("http://"+r.Host+r.RequestURI, h.cfg.Snapshot().Bool("general.enableVhost"))
	if err != nil {
		return target{}, err
	}
	tg, err := h.resolve(r.Path, info.App, info.Vhost)
	tg.info = info
	return tg, err
}

// reply 生成文件或目录请求的响应：目录先找首页文件，没有就出目录页；其余按文件处理。
func (h *Handler) reply(r *httpx.Request, tg target) httpx.Reply {
	if !isDir(tg.filePath) {
		return h.replyFile(r, tg)
	}
	if name := indexFile(tg.filePath); name != "" {
		idx := strings.TrimSuffix(tg.filePath, "/") + "/" + name
		if !isDir(idx) {
			return h.replyFile(r, target{filePath: idx, urlPath: strings.TrimSuffix(tg.urlPath, "/") + "/" + name, info: tg.info})
		}
	}
	menu, ok := h.folderMenu(tg.urlPath, tg.filePath)
	if !ok {
		return h.notFound()
	}
	errMsg, cookie := h.canAccess(r, tg, true)
	rep := httpx.Reply{Status: http.StatusOK, ContentType: "text/html", Body: []byte(menu)}
	if errMsg != "" {
		rep.Status, rep.Body = http.StatusUnauthorized, []byte(errMsg)
	}
	return withCookie(rep, cookie)
}

// notFound 生成 404 页（内容取自 http.notFound）。
func (h *Handler) notFound() httpx.Reply {
	return httpx.Reply{Status: http.StatusNotFound, ContentType: "text/html", Body: []byte(h.cfg.Snapshot().Get("http.notFound"))}
}

// withCookie 在 cookie 不为空时给响应加上 Set-Cookie 头，作用域取 Cookie 里记录的授权目录。
func withCookie(rep httpx.Reply, c *httpcookie.Cookie) httpx.Reply {
	if c != nil {
		rep.Headers = append(rep.Headers, httpx.Header{Name: "Set-Cookie", Value: c.Header(c.Attach().(*grant).path)})
	}
	return rep
}
