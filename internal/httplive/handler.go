// Package httplive 处理 HTTP-FLV、HTTPS-FLV 与 WebSocket-FLV 直播路径（*.live.flv），对外效果与官方 HttpSession 一致。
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

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/flv"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/wsx"
)

const liveSuffix = ".live.flv"

// Handler 挂在 httpx StageLive 与 StageWebSocket 上，把注册表里的 RTMP 流封装成 FLV 输出。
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

// serveHTTP 处理普通 GET 的 HTTP(S)-FLV。允许超长：鉴权、等流、管道与响应头须在同一函数里顺序完成，拆分会重复.sockInfo 与错误响应。
func (h *Handler) serveHTTP(w http.ResponseWriter, r *httpx.Request) bool {
	if r.WebSocket != nil {
		return false
	}
	info, startPTS, ok := h.parseLive(r)
	if !ok {
		return false
	}
	if err := h.authPlay(r, info); err != nil {
		h.hs.Respond(w, r.Request, httpx.Reply{Status: http.StatusUnauthorized, ContentType: "text/html", Body: []byte(err.Error()), Close: connectionClose(r)})
		return true
	}
	sock := h.sockInfo(r)
	src := h.reg.FindWait(r.Context(), info, &sock)
	if src == nil {
		h.hs.Respond(w, r.Request, httpx.Reply{Status: http.StatusNotFound, ContentType: "text/html", Body: []byte(h.cfg.Snapshot().Get("http.notFound")), Close: connectionClose(r)})
		return true
	}
	rtmpSrc, ok := src.Attachment().(rtmp.Source)
	if !ok {
		slog.Warn("RTMP 流附件类型不对", "app", info.App, "stream", info.Stream)
		return false
	}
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
		BodyReader:      pr,
		NoContentLength: true,
	}
	h.hs.Respond(w, r.Request, rep)
	return true
}

// serveWS 处理 WebSocket-FLV：路径匹配时先回 101，再在后台鉴权、等流并推送二进制 FLV 帧。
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

// runWS 在已升级的 WebSocket 上完成鉴权、等流并推送 FLV；失败时发 CLOSE 帧（状态码与官方一致取 HTTP 码）。
// 允许超长：升级后的读循环与逐标签写 WebSocket 帧须保持同一状态机，拆成多函数反而难保证关闭顺序。
func (h *Handler) runWS(ctx context.Context, conn *wsx.Conn, info media.MediaInfo, startPTS uint32, sock media.SockInfo) {
	defer func() { _ = conn.Close() }() // 尽力清理：会话结束关闭 WebSocket
	if err := h.authPlayCtx(ctx, info, sock); err != nil {
		_ = conn.WriteClose(401, err.Error()) // 尽力清理：告知鉴权失败
		return
	}
	ms := h.reg.FindWait(ctx, info, &sock)
	if ms == nil {
		_ = conn.WriteClose(404, "unknown reason") // 尽力清理：与官方 WS-FLV 无流时一致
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
	if err := conn.WriteBinary(hdr.Bytes()); err != nil {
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
			if err := conn.WriteBinary(tag.Bytes()); err != nil {
				return
			}
		}
	}
}

// parseLive 判断请求是不是 *.live.flv 直播，并解析出媒体标识与 starPts。
func (h *Handler) parseLive(r *httpx.Request) (media.MediaInfo, uint32, bool) {
	path := r.Path
	if q, _ := r.Query.Get("schema"); q != "" { // 尽力清理：无 schema 参数时走后缀判断，有则必须匹配 rtmp
		if !strings.EqualFold(q, media.SchemaRTMP) {
			return media.MediaInfo{}, 0, false
		}
	} else if !strings.HasSuffix(path, liveSuffix) {
		return media.MediaInfo{}, 0, false
	}
	trimmed := strings.TrimSuffix(path, liveSuffix)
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
	info.Schema = media.SchemaRTMP
	info.Protocol = h.streamProtocol(r)
	starPts, _ := r.Query.Get("starPts") // 尽力清理：无 starPts 时 ParseStarPts 得到 0
	startPTS := flv.ParseStarPts(starPts)
	return info, startPTS, true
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

// authPlay 同步做 on_play 鉴权。
func (h *Handler) authPlay(r *httpx.Request, info media.MediaInfo) error {
	return h.authPlayCtx(r.Context(), info, h.sockInfo(r))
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
