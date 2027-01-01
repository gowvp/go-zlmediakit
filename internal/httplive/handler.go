// Package httplive 处理 FLV、TS 和 fMP4 的 HTTP 与 WebSocket 直播请求。
package httplive

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/flv"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/wsx"
)

const (
	// 三种直播路径分别查找已启用的输出，避免在推流选项关闭协议后仍能播放。
	liveSuffix = ".live.flv"
	tsSuffix   = ".live.ts"
	mp4Suffix  = ".live.mp4"

	// SessionKind 和 SecureSessionKind 是会话表和观看者列表里 HTTP 连接的类型名，HTTPS 外面套了 SSL 会话。
	SessionKind       = "mediakit::HttpSession"
	SecureSessionKind = "toolkit::SessionWithSSL<mediakit::HttpSession>"
)

// Handler 挂在 httpx StageLive 与 StageWebSocket 上，按协议选择注册表里的媒体源。
type Handler struct {
	cfg   *config.Config
	hs    *httpx.Server
	hooks *hook.Client
	reg   *media.Registry
}

// New 创建直播处理器并注册到 HTTP 核心的直播阶段与 WebSocket 阶段。
func New(hs *httpx.Server, cfg *config.Config, hooks *hook.Client, reg *media.Registry) *Handler {
	h := &Handler{cfg: cfg, hs: hs, hooks: hooks, reg: reg}
	hs.Handle(httpx.StageLive, h.serveHTTP)
	hs.Handle(httpx.StageWebSocket, h.serveWS)
	return h
}

// serveHTTP 处理普通 GET 的 HTTP(S) 直播。允许超长：鉴权、等流、管道与响应头须在同一函数里顺序完成，拆分会重复.sockInfo 与错误响应。
func (h *Handler) serveHTTP(w http.ResponseWriter, r *httpx.Request) bool {
	if r.WebSocket != nil {
		return false
	}
	info, startPTS, ok := h.parseLive(r)
	if !ok {
		return false
	}
	sock := h.sockInfo(r)
	flow := &liveFlow{started: time.Now()}
	if err := h.authPlayCtx(r.Context(), info, sock); err != nil {
		h.hs.Respond(w, r.Request, httpx.Reply{Status: http.StatusUnauthorized, ContentType: "text/html", Body: []byte(err.Error()), Close: connectionClose(r)})
		return true
	}
	src := h.reg.FindWait(r.Context(), info, &sock)
	if src == nil {
		h.hs.Respond(w, r.Request, httpx.Reply{Status: http.StatusNotFound, ContentType: "text/html", Body: []byte(h.cfg.Snapshot().Get("http.notFound")), Close: connectionClose(r)})
		return true
	}
	flow.traffic = h.reg.OpenTraffic(info)
	defer flow.traffic.Close()
	defer src.AttachPlayer(media.Player{Sock: sock, TypeID: httpSessionKind(info.Protocol == "https")})()
	if info.Schema != media.SchemaRTMP {
		defer h.reportFlow(flow, info, sock)
		h.serveContainer(w, r, src, flow)
		return true
	}
	rtmpSrc, ok := src.Attachment().(rtmp.Source)
	if !ok {
		slog.Warn("RTMP 流附件类型不对", "app", info.App, "stream", info.Stream)
		return false
	}
	defer h.reportFlow(flow, info, sock)
	pr, pw := io.Pipe()
	go func() {
		defer func() { _ = pw.Close() }() // 尽力清理：封装结束关闭管道写端
		m := flv.NewMuxer(rtmpSrc, startPTS)
		if err := m.WriteHeaderBlock(pw); err != nil {
			return
		}
		_ = m.Pump(r.Context(), pw, nil) // 尽力清理：客户端断开时 Pump 自行结束，错误由管道关闭体现
	}()
	rep := httpx.Reply{
		Status: http.StatusOK, ContentType: "video/x-flv",
		Headers:         []httpx.Header{{Name: "Cache-Control", Value: "no-store"}},
		BodyReader:      streamReader{pr, flow},
		OnBodyWritten:   flow.traffic.Writer(),
		NoContentLength: true,
	}
	h.hs.Respond(w, r.Request, rep)
	return true
}

// serveWS 处理 WebSocket 直播：路径匹配时先回 101，再在后台鉴权、等流并推送二进制媒体帧。
func (h *Handler) serveWS(w http.ResponseWriter, r *httpx.Request) bool {
	if r.WebSocket == nil {
		return false
	}
	info, startPTS, ok := h.parseLive(r)
	if !ok {
		return false
	}
	conn, ok := h.hs.Upgrade(w, r.Request, *r.WebSocket, []httpx.Header{{Name: "Cache-Control", Value: "no-store"}})
	if !ok {
		return true
	}
	go h.runWS(context.WithoutCancel(r.Context()), conn, info, startPTS, h.sockInfo(r))
	return true
}

// runWS 在已升级的 WebSocket 上完成鉴权、等流并推送媒体；失败时发 CLOSE 帧（状态码与官方一致取 HTTP 码）。
// 允许超长：升级后的读循环与逐标签写 WebSocket 帧须保持同一状态机，拆成多函数反而难保证关闭顺序。
func (h *Handler) runWS(ctx context.Context, conn *wsx.Conn, info media.MediaInfo, startPTS uint32, sock media.SockInfo) {
	defer func() { _ = conn.Close() }() // 尽力清理：会话结束关闭 WebSocket
	flow := &liveFlow{started: time.Now()}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go watchWS(conn, cancel)
	if err := h.authPlayCtx(ctx, info, sock); err != nil {
		_ = conn.WriteClose(401, err.Error()) // 尽力清理：告知鉴权失败
		return
	}
	ms := h.reg.FindWait(ctx, info, &sock)
	if ms == nil {
		_ = conn.WriteClose(404, "unknown reason") // 尽力清理：与官方 WS-FLV 无流时一致
		return
	}
	defer func() {
		flow.total = conn.SentBytes()
		h.reportFlow(flow, info, sock)
	}()
	counter := h.reg.OpenTraffic(info)
	defer counter.Close()
	writeBinary := conn.WriteBinary
	if counter != nil {
		writeBinary = func(data []byte) error { return conn.WriteBinaryCount(data, counter.Out) }
	}
	defer ms.AttachPlayer(media.Player{Sock: sock, TypeID: httpSessionKind(info.Protocol == "wss")})()
	if info.Schema != media.SchemaRTMP {
		if err := pumpContainer(ctx, ms, writeBinary); err != nil {
			slog.Debug("WebSocket 直播结束", "err", err)
		}
		return
	}
	rtmpSrc, ok := ms.Attachment().(rtmp.Source)
	if !ok {
		_ = conn.WriteClose(500, "unknown reason") // 尽力清理：附件类型异常只能关连接
		return
	}
	m := flv.NewMuxer(rtmpSrc, startPTS)
	var hdr bytes.Buffer
	if err := m.WriteHeaderBlock(&hdr); err != nil {
		return
	}
	if err := writeBinary(hdr.Bytes()); err != nil {
		return
	}
	sub := rtmpSrc.Subscribe()
	defer sub.Close()
	skip := startPTS > 0
	for {
		select {
		case <-ctx.Done():
			return
		case item, ok := <-sub.C():
			if !ok {
				return
			}
			pkt := item.Data
			if skip {
				if pkt.Timestamp < startPTS {
					continue
				}
				skip = false
			}
			var tag bytes.Buffer
			if err := flv.WriteTag(&tag, pkt); err != nil {
				return
			}
			if err := writeBinary(tag.Bytes()); err != nil {
				return
			}
		}
	}
}

// liveRoute 优先匹配显式 schema，未指定时才根据路径后缀判断封装格式。
func liveRoute(r *httpx.Request) (string, string) {
	q, hasSchema := r.Query.Get("schema")
	for _, route := range []struct{ schema, suffix string }{
		{media.SchemaRTMP, liveSuffix},
		{media.SchemaTS, tsSuffix},
		{media.SchemaFMP4, mp4Suffix},
	} {
		if strings.EqualFold(q, route.schema) || ((!hasSchema || q == "") && strings.HasSuffix(r.Path, route.suffix)) {
			return route.schema, strings.TrimSuffix(r.Path, route.suffix)
		}
	}
	return "", ""
}

// parseLive 解析播放请求，保留原始查询参数供播放鉴权使用。
func (h *Handler) parseLive(r *httpx.Request) (media.MediaInfo, uint32, bool) {
	schema, trimmed := liveRoute(r)
	if schema == "" {
		return media.MediaInfo{}, 0, false
	}
	rawURL := "http://" + r.Host + trimmed
	if r.RequestURI != "" {
		if i := strings.IndexByte(r.RequestURI, '?'); i >= 0 {
			rawURL += r.RequestURI[i:]
		}
	}
	snap := h.cfg.Snapshot()
	info, err := media.ParseMediaInfo(rawURL, snap.Bool("general.enableVhost"))
	if err != nil || info.App == "" || info.Stream == "" {
		return media.MediaInfo{}, 0, false
	}
	info.Schema = schema
	info.Protocol = h.streamProtocol(r)
	starPts, _ := r.Query.Get("starPts") // 尽力清理：无 starPts 时 ParseStarPts 得到 0
	startPTS := flv.ParseStarPts(starPts)
	return info, startPTS, true
}

// httpSessionKind 返回观看者列表里 HTTP 连接的类型名：明文是 HttpSession，HTTPS 外面套 SSL 会话。
func httpSessionKind(secure bool) string {
	if secure {
		return SecureSessionKind
	}
	return SessionKind
}

// streamProtocol 返回对外显示的协议名：http/https 或 ws/wss。
func (h *Handler) streamProtocol(r *httpx.Request) string {
	if r.WebSocket != nil {
		if r.TLS != nil {
			return "wss"
		}
		return "ws"
	}
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

// authPlayCtx 在 ctx 下调用 Hook 播放鉴权。
func (h *Handler) authPlayCtx(ctx context.Context, info media.MediaInfo, sock media.SockInfo) error {
	if h.hooks == nil {
		return nil
	}
	return h.hooks.Play(ctx, info, hook.SessionFrom(&sock))
}

// sockInfo 抽取连接两端信息供 Hook 与 on_stream_not_found 使用。
func (h *Handler) sockInfo(r *httpx.Request) media.SockInfo {
	ip, port := localAddr(r.Request)
	return media.SockInfo{
		PeerIP: h.hs.PeerIP(r.Request), PeerPort: uint16(httpx.PeerPort(r.Request)),
		LocalIP: ip, LocalPort: port, Identifier: h.hs.SessionID(r.Request),
	}
}

// localAddr 返回本端地址。
func localAddr(r *http.Request) (string, uint16) {
	a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return "", 0
	}
	host, portStr, err := net.SplitHostPort(a.String())
	if err != nil {
		return a.String(), 0
	}
	p, _ := strconv.Atoi(portStr) // 尽力清理：端口解析失败时返回 0，与官方取不到端口时一致
	return host, uint16(p)
}

// connectionClose 判断响应是否应带 Connection: close。
func connectionClose(r *httpx.Request) bool {
	return r.Close && r.ProtoAtLeast(1, 1)
}
