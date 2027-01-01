package httpfile

import (
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hls"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpcookie"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// hlsIndexSuffix 是 HLS 播放地址的结尾：以它结尾的请求按「播放 HLS」处理，流名是去掉它之后的部分。
	hlsIndexSuffix = "/hls.m3u8"
	// fmp4Suffix 将 fMP4 索引请求送往独立的媒体源和鉴权。
	fmp4Suffix = "/hls.fmp4.m3u8"
	// dashSuffix 和 fMP4 索引走同一播放会话，只有清单内容不同。
	dashSuffix = "/dash.mpd"

	// schemaHLS 是 HLS 流在注册表里的协议名。
	schemaHLS = "hls"

	// hlsCookieLife 是 HLS 播放 Cookie 的有效期：播放器每请求一次（索引或切片）就续期，
	// 60 秒内没有任何请求就失效，下一次请求重新做 on_play 鉴权。
	hlsCookieLife = 60 * time.Second

	// findSrcInterval 是找到流之后的一段时间：这段时间内流如果不在了，不再去注册表里找（避免频繁加全局锁），
	// 索引直接按磁盘文件回复。
	findSrcInterval = 3 * time.Second
)

// hlsState 是 HLS 播放 Cookie 带的状态：播放会话，以及它找流的进度。
// 同一个播放器可能同时发几个请求，所以字段由锁保护。
type hlsState struct {
	player    *hls.Player
	streamURL string // 鉴权时的协议、虚拟主机、应用和流名，防止 MPD 串流。

	mu      sync.Mutex
	findSrc bool      // 是否已经找到过这路流
	findAt  time.Time // 上一次找到流的时间
	root    string    // 找到流之后记下的 HLS 保存目录，之后的请求用它定位文件；可能为空
}

// found 记下找到了流：登记为观看者（让按需生成开始工作），记下找到的时间和 HLS 保存目录。
func (s *hlsState) found(m *hls.Media) {
	s.player.SetMedia(m)
	s.player.AddByteUsage(0)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.findSrc, s.findAt, s.root = true, time.Now(), m.SavePath()
}

// recentlyFound 返回最近一小段时间内是不是找到过流。
func (s *hlsState) recentlyFound() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.findSrc && time.Since(s.findAt) < findSrcInterval
}

// rootPath 返回记下的 HLS 保存目录。
func (s *hlsState) rootPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.root
}

// hlsStateOf 返回 Cookie 带的 HLS 状态；Cookie 为空或不是 HLS 播放 Cookie 时返回 nil。
func hlsStateOf(c *httpcookie.Cookie) *hlsState {
	if c == nil {
		return nil
	}
	if g, ok := c.Attach().(*grant); ok {
		return g.hls
	}
	return nil
}

// markHLS 判断请求是不是播放 HLS：接了 HLS 服务且匹配 TS、fMP4 或 DASH 索引时，
// 按格式选协议，从流名去掉对应的索引后缀。DASH 只移除最后的文件名，保留同名的父目录。
func (h *Handler) markHLS(tg target) target {
	suffix, schema := hlsIndexSuffix, schemaHLS
	if strings.HasSuffix(tg.filePath, dashSuffix) {
		suffix, schema = dashSuffix, media.SchemaHLSFMP4
	} else if strings.HasSuffix(tg.filePath, fmp4Suffix) {
		suffix, schema = fmp4Suffix, media.SchemaHLSFMP4
	}
	if h.hls == nil || !strings.HasSuffix(tg.filePath, suffix) {
		return tg
	}
	tg.hls = true
	tg.dash = suffix == dashSuffix
	tg.info.Schema = schema
	if tg.dash {
		tg.info.Stream = strings.TrimSuffix(tg.info.Stream, suffix)
	} else {
		tg.info.Stream = strings.ReplaceAll(tg.info.Stream, suffix, "")
	}
	return tg
}

// askPlay 为一个没有 Cookie 的 HLS 播放请求做 on_play 鉴权，并登记播放 Cookie：
// 不管鉴权通过与否都登记（有效期 60 秒），失败的结果缓存下来，所以失败后的重复请求不会再打扰 Hook 服务。
// Cookie 的作用目录是请求路径所在的目录，也就是这路流的目录。
func (h *Handler) askPlay(r *httpx.Request, tg target, params string) (string, *httpcookie.Cookie) {
	sock := h.sockInfo(r)
	errMsg := ""
	if h.hooks != nil {
		if err := h.hooks.Play(r.Context(), tg.info, hook.SessionFrom(&sock)); err != nil {
			errMsg = err.Error()
		}
	}
	scope := tg.urlPath[:strings.LastIndex(tg.urlPath, "/")+1]
	g := &grant{path: normalizeCookiePath(scope), errMsg: errMsg, hls: &hlsState{player: h.hls.NewPlayer(tg.info, sock), streamURL: tg.info.URL()}}
	return errMsg, h.cookies.AddFor(cookieName, params, hlsCookieLife, g)
}

// sockInfo 取请求所在连接的两端信息和会话标识，供 HLS 观看者列表和 on_stream_not_found 用。
func (h *Handler) sockInfo(r *httpx.Request) media.SockInfo {
	ip, port := localAddr(r.Request)
	return media.SockInfo{
		PeerIP: h.hs.PeerIP(r.Request), PeerPort: uint16(httpx.PeerPort(r.Request)),
		LocalIP: ip, LocalPort: port, Identifier: h.hs.SessionID(r.Request),
	}
}

// localAddr 返回连接本端的 IP 和端口，取不到时返回空串和 0。
func localAddr(r *http.Request) (string, uint16) {
	a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return "", 0
	}
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return a.String(), 0
	}
	return ap.Addr().Unmap().WithZone("").String(), ap.Port()
}

// replyIndex 回复 HLS 或 DASH 清单：优先用内存里的索引。会话已经知道流在哪就直接取；
// 最近刚找过流（流可能刚好没了）就按磁盘文件回复；否则去注册表找流（流没注册时会等一等，并触发按需拉流），
// 找到后让会话成为观看者，再等第一份索引生成。流不在线时按磁盘文件回复，通常是 404。
func (h *Handler) replyIndex(r *httpx.Request, tg target, cookie *httpcookie.Cookie) httpx.Reply {
	hs := hlsStateOf(cookie)
	if hs == nil {
		slog.Warn("访问播放清单时没有 HLS 播放 Cookie", "path", tg.filePath)
		return withCookie(h.sendFile(r, tg.filePath), cookie)
	}
	path := h.hlsPath(r, tg, hs.rootPath())
	if m := hs.player.Media(); m != nil && m.Source().Schema() == tg.info.Schema {
		if tg.dash {
			return h.hlsReply(r, cookie, hs, path, m.DASH())
		}
		return h.hlsReply(r, cookie, hs, path, m.Index())
	}
	if hs.recentlyFound() {
		return h.hlsReply(r, cookie, hs, path, "")
	}
	m := h.hls.Find(r.Context(), tg.info, h.sockInfo(r))
	if m == nil {
		return h.hlsReply(r, cookie, hs, path, "")
	}
	hs.found(m)
	wait := m.WaitIndex
	if tg.dash {
		wait = m.WaitDASH
	}
	index, ok := wait(r.Context())
	if !ok {
		// 客户端断开或流关闭了：没有内存索引，按磁盘文件回复。
		return h.hlsReply(r, cookie, hs, path, "")
	}
	return h.hlsReply(r, cookie, hs, path, index)
}

// replySegment 回复带着 HLS 播放 Cookie 的其他文件（主要是切片）：文件从 HLS 保存目录取，流量计入这个会话。
func (h *Handler) replySegment(r *httpx.Request, tg target, cookie *httpcookie.Cookie, hs *hlsState) httpx.Reply {
	rep := h.sendFile(r, h.hlsPath(r, tg, hs.rootPath()))
	hs.player.AddByteUsage(replySize(rep))
	attachHLSTraffic(&rep, hs.player)
	return withCookie(rep, cookie)
}

// hlsPath 返回 HLS 文件在磁盘上的位置：会话记下了 HLS 保存目录就以它为网站根目录重新定位，否则沿用原来的位置。
func (h *Handler) hlsPath(r *httpx.Request, tg target, root string) string {
	if root == "" {
		return tg.filePath
	}
	rt, err := h.resolveIn(r.Path, tg.info.App, tg.info.Vhost, root)
	if err != nil {
		return tg.filePath
	}
	return rt.filePath
}

// hlsReply 生成 m3u8 的响应：content 不为空时用它（内存里的索引，一律 200，不看 Range），为空时读磁盘文件；
// 响应体的字节数计入会话的流量。
func (h *Handler) hlsReply(r *httpx.Request, cookie *httpcookie.Cookie, hs *hlsState, path, content string) httpx.Reply {
	var rep httpx.Reply
	if content != "" {
		rep = h.memoryFile(path, content)
	} else {
		rep = h.sendFile(r, path)
	}
	hs.player.AddByteUsage(replySize(rep))
	attachHLSTraffic(&rep, hs.player)
	return withCookie(rep, cookie)
}

// memoryFile 把一段内存里的文字当文件回复，类型按 path 的扩展名定。
func (h *Handler) memoryFile(path, content string) httpx.Reply {
	ctype := httpx.FileContentType(path) + "; charset=" + h.cfg.Snapshot().Get("http.charSet")
	return httpx.Reply{Status: http.StatusOK, Headers: []httpx.Header{{Name: "Content-Type", Value: ctype}}, Body: []byte(content)}
}

// replySize 返回响应体的字节数。
func replySize(rep httpx.Reply) uint64 {
	if rep.BodyReader != nil {
		return uint64(max(rep.BodySize, 0))
	}
	return uint64(len(rep.Body))
}

// attachHLSTraffic 按实际 HLS 响应累计播放字节。
func attachHLSTraffic(rep *httpx.Reply, p *hls.Player) {
	if rep.Status != 200 && rep.Status != 206 {
		return
	}
	counter := p.OpenTraffic()
	if counter == nil {
		return
	}
	rep.OnBodyWritten = counter.Out
	rep.OnBodyDone = counter.Close
}
