package httpx

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/version"
	"github.com/gowvp/go-zlmediakit/internal/wsx"
)

const (
	// shutdownGrace 是 Close 之前等在途请求结束的最长时间。
	shutdownGrace = time.Second

	// allowedMethods 是 OPTIONS 响应 Allow 头的内容，也是核心认识的方法集合。
	allowedMethods = "GET, POST, PUT, HEAD, OPTIONS, DELETE"
)

// Stage 是请求处理的阶段，顺序对应官方版 HttpSession 里依次尝试的环节。
type Stage int

const (
	// StageWebSocket 在带 Sec-WebSocket-Key 的 GET 请求上最先尝试（直播路径的 WebSocket 升级）；没人接手就回 501。
	StageWebSocket Stage = iota

	// StageEvent 对应官方版的 kBroadcastHttpRequest 广播，HTTP API 挂在这里；GET、POST、PUT、DELETE 都会经过。
	StageEvent

	// StageLive 只在 GET 上尝试，放 HTTP-FLV、HTTP-TS、HTTP-fMP4 的直播输出。
	StageLive

	// StageFile 只在 GET 上尝试，放静态文件与目录；没人接手就回 404 页。
	StageFile

	stageCount
)

// Request 是交给处理器的请求：标准库的请求外加按官方版规则解码后的路径和查询参数。
type Request struct {
	*http.Request

	// Path 是 URL 路径部分经 URLDecodePath 解码后的结果。
	Path string

	// Query 是查询串解析结果，值已经按 URLDecodeComponent 解码，键保持原样。
	Query Args

	// WebSocket 在请求带非空的 Sec-WebSocket-Key 时有值，否则为 nil。
	WebSocket *wsx.Handshake
}

// Handler 处理一个请求，返回 true 表示已经接手（已回复，或会自己回复），后续阶段不再尝试。
type Handler func(w http.ResponseWriter, r *Request) bool

// Server 是 HTTP 服务核心；Handle 注册各阶段的处理器，Serve 在监听器上提供服务。
type Server struct {
	cfg        *config.Config
	serverName string

	sessionSeq atomic.Uint64

	mu       sync.RWMutex
	handlers [stageCount][]Handler
	srvs     []*http.Server
	closed   bool
	upgraded map[*upgradedConn]struct{}
}

// New 创建服务核心，配置每个请求都从 cfg 当前快照里读取，所以配置重载后新请求立即生效。
func New(cfg *config.Config) *Server {
	return &Server{cfg: cfg, serverName: version.ServerName()}
}

// Handle 在某个阶段追加一个处理器，同阶段按注册先后依次尝试。
func (s *Server) Handle(stage Stage, h Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[stage] = append(s.handlers[stage], h)
}

// run 依次尝试某个阶段的处理器，有一个接手就返回 true。
func (s *Server) run(stage Stage, w http.ResponseWriter, r *Request) bool {
	s.mu.RLock()
	hs := s.handlers[stage]
	s.mu.RUnlock()
	for _, h := range hs {
		if h(w, r) {
			return true
		}
	}
	return false
}

// Serve 在监听器上提供 HTTP 服务，直到 Close；正常关闭时返回 nil。
// 同一个 Server 可以在多个监听器（比如 HTTP 和 HTTPS 端口）上各调用一次 Serve，处理器共用，Close 会全部关闭。
// 连接空闲超时取 http.keepAliveSecond，启动时读一次；TLSNextProto 设成空表，是为了在 TLS 监听器上也不启用 HTTP/2（官方版只讲 HTTP/1.x）。
func (s *Server) Serve(ln net.Listener) error {
	keepAlive := time.Duration(s.cfg.Snapshot().Int("http.keepAliveSecond")) * time.Second
	srv := &http.Server{
		Handler:           s,
		IdleTimeout:       keepAlive,
		ReadHeaderTimeout: keepAlive,
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
		TLSNextProto:      map[string]func(*http.Server, *tls.Conn, http.Handler){},
		ConnContext:       connContext,
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ln.Close()
	}
	s.srvs = append(s.srvs, srv)
	s.mu.Unlock()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// connContext 把连接在会话表里的 id 放进这条连接上所有请求的上下文，让请求能回答「我属于哪个会话」。
func connContext(ctx context.Context, c net.Conn) context.Context {
	if id := netx.ConnSessionID(c); id != "" {
		return context.WithValue(ctx, sessionIDKey{}, id)
	}
	return ctx
}

// Close 关闭所有监听并断开所有连接；没有调用过 Serve 时什么也不做。
func (s *Server) Close() error {
	s.mu.Lock()
	s.closed = true
	srvs := s.srvs
	s.srvs = nil
	upgraded := s.upgraded
	s.upgraded = nil
	s.mu.Unlock()
	for c := range upgraded {
		// 直接关底层连接，打断可能阻塞的 WebSocket 写入。
		if err := c.Conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			slog.Debug("关闭已升级的 HTTP 连接失败", "err", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	var errs []error
	for _, srv := range srvs {
		if err := srv.Shutdown(ctx); err != nil {
			errs = append(errs, srv.Close())
		}
	}
	return errors.Join(errs...)
}

// newRequest 按官方版规则拆开请求目标：路径部分用 URLDecodePath 解码，查询串解析成参数。
// 请求目标不以 / 开头时返回 false（官方版直接断开连接）。
func newRequest(r *http.Request) (*Request, bool) {
	rawPath, rawQuery, _ := strings.Cut(r.RequestURI, "?")
	if !strings.HasPrefix(rawPath, "/") {
		return nil, false
	}
	req := &Request{Request: r, Path: URLDecodePath(rawPath), Query: ParseQuery(rawQuery)}
	if hs, ok := wsx.ParseHandshake(r.Header); ok && r.Method == http.MethodGet {
		req.WebSocket = &hs
	}
	return req, true
}

// hasBothLengthHeaders 判断请求是否同时带了 Transfer-Encoding 和 Content-Length。
// 标准库解析时会把这两个头都从 Header 里删掉，但在两者并存时（请求有走私嫌疑）会把 Close 置为 true，
// 所以「有传输编码、Close 为 true、而客户端自己没有写 Connection: close」就说明两个头并存。
func hasBothLengthHeaders(r *http.Request) bool {
	if len(r.TransferEncoding) == 0 || !r.Close {
		return false
	}
	for _, v := range r.Header.Values("Connection") {
		if strings.Contains(strings.ToLower(v), "close") {
			return false
		}
	}
	return true
}

// ServeHTTP 实现 http.Handler：先做方法、传输编码、请求体大小的检查，再按方法走各处理阶段。
func (s *Server) ServeHTTP(w http.ResponseWriter, hr *http.Request) {
	r, ok := newRequest(hr)
	if !ok {
		s.dropConnection(w, hr)
		return
	}
	snap := s.cfg.Snapshot()
	switch {
	case hasBothLengthHeaders(hr):
		// 官方版对同时带 Transfer-Encoding 和 Content-Length 的请求回 400 并断开。
		s.Respond(w, hr, Reply{Status: http.StatusBadRequest, Close: true})
	case len(hr.TransferEncoding) > 0:
		// 官方版不支持带 Transfer-Encoding 的请求体，回 501 并断开。
		s.Respond(w, hr, Reply{Status: http.StatusNotImplemented, Close: true})
	case !isKnownMethod(hr.Method):
		s.Respond(w, hr, Reply{Status: http.StatusMethodNotAllowed, Close: true})
	case hr.ContentLength > int64(snap.Int("http.maxReqSize")):
		s.Respond(w, hr, Reply{Status: http.StatusRequestEntityTooLarge, Close: true})
	default:
		if err := bufferBody(hr); err != nil {
			s.logWriteError(hr, err)
			s.dropConnection(w, hr)
			return
		}
		s.dispatch(w, r, snap)
	}
}

// bufferBody 把请求体整个读进内存再交给处理器，和官方版一样：处理器看到的总是完整的请求体，
// 客户端发了 Expect: 100-continue 的话，读取时标准库会放行它发送，之后响应也能保持长连接。
// 调用前已经确认 Content-Length 不超过 http.maxReqSize，所以占用内存有上限。
func bufferBody(r *http.Request) error {
	if r.ContentLength <= 0 {
		return nil
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return nil
}

// isKnownMethod 判断是不是官方版认识的方法；方法名区分大小写。
func isKnownMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// dispatch 按方法分发：HEAD 一律回 200，OPTIONS 回 Allow，GET 依次走四个阶段，POST、PUT、DELETE 只走事件阶段。
func (s *Server) dispatch(w http.ResponseWriter, r *Request, snap *config.Snapshot) {
	// 标准库解析请求时会把 Connection: close 从头里摘掉并记在 r.Close 上；HTTP/1.0 默认关闭不算客户端要求，
	// 官方版对它回 keep-alive。
	closeAfter := r.Close && r.ProtoAtLeast(1, 1)
	switch r.Method {
	case http.MethodHead:
		// 官方版对 HEAD 不查资源，一律 200，且不理会请求里的 Connection: close。
		s.Respond(w, r.Request, Reply{Status: http.StatusOK})
	case http.MethodOptions:
		hdr := append([]Header{{"Allow", allowedMethods}}, s.preflightHeaders(r.Request)...)
		s.Respond(w, r.Request, Reply{Status: http.StatusOK, Headers: hdr, Close: true})
	case http.MethodGet:
		s.serveGet(w, r, snap, closeAfter)
	default:
		if !s.run(StageEvent, w, r) {
			s.Respond(w, r.Request, Reply{Status: http.StatusNotFound, Close: closeAfter})
		}
	}
}

// serveGet 处理 GET：WebSocket 升级、事件、直播、文件，全都没人接手就回 404 页。
func (s *Server) serveGet(w http.ResponseWriter, r *Request, snap *config.Snapshot, closeAfter bool) {
	if r.WebSocket != nil {
		if !s.run(StageWebSocket, w, r) {
			s.Respond(w, r.Request, Reply{Status: http.StatusNotImplemented, Headers: webSocketHeaders(*r.WebSocket), Close: true})
		}
		return
	}
	for _, stage := range []Stage{StageEvent, StageLive, StageFile} {
		if s.run(stage, w, r) {
			return
		}
	}
	s.Respond(w, r.Request, Reply{
		Status: http.StatusNotFound, ContentType: "text/html", Body: []byte(snap.Get("http.notFound")), Close: closeAfter,
	})
}

// webSocketHeaders 把握手结果转成响应头，名字按官方版的写法（Sec-WebSocket-Accept 里 WebSocket 的 S 大写）输出。
func webSocketHeaders(hs wsx.Handshake) []Header {
	hdr := []Header{{"Upgrade", "websocket"}, {"Connection", "Upgrade"}, {"Sec-WebSocket-Accept", hs.Accept}}
	if hs.Protocol != "" {
		hdr = append(hdr, Header{"Sec-WebSocket-Protocol", hs.Protocol})
	}
	return hdr
}

// Upgrade 发送 101 Switching Protocols 并返回 WebSocket 连接；extra 是除握手头外的附加响应头。
func (s *Server) Upgrade(w http.ResponseWriter, r *http.Request, hs wsx.Handshake, extra []Header) (*wsx.Conn, bool) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, false
	}
	conn, br, err := hj.Hijack()
	if err != nil {
		s.logWriteError(r, err)
		return nil, false
	}
	con := s.trackUpgrade(conn)
	if con == nil {
		_ = conn.Close() // 尽力清理：服务已关闭，拒绝新升级
		return nil, false
	}
	rep := Reply{Status: http.StatusSwitchingProtocols, Headers: append(webSocketHeaders(hs), extra...), NoContentLength: true}
	hsOut := s.buildHeaders(r, rep)
	var buf bytes.Buffer
	buf.WriteString("HTTP/1.1 101 Switching Protocol\r\n")
	for _, kv := range hsOut.sorted() {
		buf.WriteString(kv.Name + ": " + kv.Value + "\r\n")
	}
	buf.WriteString("\r\n")
	if _, err := con.Write(buf.Bytes()); err != nil {
		s.logWriteError(r, err)
		_ = con.Close() // 尽力清理：握手响应写失败
		return nil, false
	}
	return wsx.NewConn(con, br), true
}

// upgradedConn 归还 hijack 后的连接；net/http 的 Shutdown 不管理它们。
type upgradedConn struct {
	net.Conn
	server *Server
}

// Close 从服务摘除连接，避免长期运行积累已断开的 WebSocket。
func (c *upgradedConn) Close() error {
	c.server.mu.Lock()
	delete(c.server.upgraded, c)
	c.server.mu.Unlock()
	return c.Conn.Close()
}

// trackUpgrade 登记仍然开放的 WebSocket，保证热切换能切断旧连接。
func (s *Server) trackUpgrade(conn net.Conn) *upgradedConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	if s.upgraded == nil {
		s.upgraded = make(map[*upgradedConn]struct{})
	}
	out := &upgradedConn{Conn: conn, server: s}
	s.upgraded[out] = struct{}{}
	return out
}

// Drop 不回任何响应直接断开连接，给处理器在遇到官方版会抛异常关会话的请求时用。
func (s *Server) Drop(w http.ResponseWriter, r *http.Request) { s.dropConnection(w, r) }

// dropConnection 不回任何响应直接断开连接，对应官方版遇到非法请求时抛异常关会话。
func (s *Server) dropConnection(w http.ResponseWriter, r *http.Request) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return
	}
	conn, _, err := hj.Hijack()
	if err != nil {
		s.logWriteError(r, err)
		return
	}
	_ = conn.Close() // 尽力清理：非法请求，直接断开
}

// logWriteError 记录写响应时的错误；对端中途断开很常见，只记 debug。
func (s *Server) logWriteError(r *http.Request, err error) {
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
		return
	}
	slog.Debug("写 HTTP 响应失败", "remote", r.RemoteAddr, "method", r.Method, "err", err)
}
