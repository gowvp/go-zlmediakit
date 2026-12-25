package httpx

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"sync"

	"github.com/gowvp/go-zlmediakit/internal/netx"
)

const framingHeaderLimit = http.DefaultMaxHeaderBytes + 4096
const framingReadLimit = 4096

type framingMarker struct {
	transfer, hasLength bool
	length              int64
}
type framingObserverKey struct{}
type framingOwner interface{ framingObserver() *framingConn }

type framingListener struct{ net.Listener }

// Accept 在标准库读取请求之前接入观察层，不改写连接字节。
func (l framingListener) Accept() (net.Conn, error) {
	nc, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	c := &framingConn{Conn: nc}
	if tc, ok := nc.(*tls.Conn); ok {
		return &framingTLSConn{framingConn: c, tls: tc}, nil
	}
	return &framingPlainConn{framingConn: c}, nil
}

// framingConn 仅观察原始请求头并跳过已知长度的正文；标准库独立解析验证原始字节。
// 每次只向标准库交付当前请求头或正文边界以内的数据。
type framingConn struct {
	net.Conn
	mu           sync.Mutex
	header       []byte
	lineLength   int
	previousPost bool
	leading      int
	bodyLeft     int64
	bypass       bool
	failed       bool
	markers      [2]framingMarker
	markerCount  int
	pending      []byte
	pendingErr   error
}

// framingObserver 返回当前连接唯一的观察器。
func (c *framingConn) framingObserver() *framingConn { return c }

// SessionID 保留底层连接的会话标识。
func (c *framingConn) SessionID() string { return netx.ConnSessionID(c.Conn) }

// Read 由标准库串行调用（包括后台单字节读取）；绝不持锁进行阻塞的底层读取。
func (c *framingConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	c.mu.Lock()
	p = c.readWindow(p)
	if len(c.pending) > 0 || c.pendingErr != nil {
		n, err := c.readPending(p)
		c.mu.Unlock()
		return n, err
	}
	c.mu.Unlock()
	n, err := c.Conn.Read(p)
	if n == 0 {
		return n, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.readObserved(p[:n], err)
}

// readWindow 限制单次读取量及已知长度正文的边界；调用方持锁。
func (c *framingConn) readWindow(p []byte) []byte {
	if c.bypass {
		return p
	}
	if c.bodyLeft > 0 {
		return p[:int(min(int64(len(p)), c.bodyLeft))]
	}
	return p[:min(len(p), framingReadLimit)]
}

// readPending 直接消费暂存的未交付字节，不二次复制或重新排序；调用方持锁。
func (c *framingConn) readPending(p []byte) (int, error) {
	n := c.observe(c.pending[:min(len(p), len(c.pending))])
	copy(p, c.pending[:n])
	c.pending = c.pending[n:]
	if len(c.pending) > 0 {
		return n, nil
	}
	c.pending = nil
	err := c.pendingErr
	c.pendingErr = nil
	return n, err
}

// readObserved 只暂存当前边界以后的未交付字节及对应的读取错误；调用方持锁。
func (c *framingConn) readObserved(p []byte, err error) (int, error) {
	n := c.observe(p)
	if n < len(p) {
		c.pending = bytes.Clone(p[n:])
		c.pendingErr = err
		return n, nil
	}
	return n, err
}

// observe 在持锁时推进当前边界；后台单字节读取不能越过下一个请求头。
func (c *framingConn) observe(p []byte) int {
	if c.bypass {
		return len(p)
	}
	if c.bodyLeft > 0 {
		n := min(int64(len(p)), c.bodyLeft)
		c.bodyLeft -= n
		return int(n)
	}
	for i, v := range p {
		// 与标准库一致，仅在 POST 之后容忍最多四个前导 CR/LF 字节。
		if c.previousPost && len(c.header) == 0 && c.leading < 4 && (v == '\r' || v == '\n') {
			c.leading++
			continue
		}
		if len(c.header) >= framingHeaderLimit {
			c.fail()
			return len(p)
		}
		c.header = append(c.header, v)
		if v != '\n' {
			c.lineLength++
			continue
		}
		blank := c.lineLength == 0 || (c.lineLength == 1 && len(c.header) >= 2 && c.header[len(c.header)-2] == '\r')
		c.lineLength = 0
		if !blank {
			continue
		}
		c.finishHeader()
		return i + 1
	}
	return len(p)
}

// fail 永久停止观察，仍向标准库原样转发数据；调用方持锁。
func (c *framingConn) fail() {
	c.failed = true
	c.bypass = true
	c.header = nil
	c.markerCount = 0
}

// mark 保存当前已交付头部的标记；队列满时停止观察而不改变请求语义。
func (c *framingConn) mark(m framingMarker) {
	if c.markerCount == len(c.markers) {
		c.fail()
		return
	}
	c.markers[c.markerCount] = m
	c.markerCount++
}

// finishHeader 读取已观察到的 MIME 头，仅提取传输编码与正文长度。
func (c *framingConn) finishHeader() {
	rd := textproto.NewReader(bufio.NewReader(bytes.NewReader(c.header)))
	line, err := rd.ReadLine()
	if err != nil || line == "" {
		c.fail()
		return
	}
	h, err := rd.ReadMIMEHeader()
	c.header = nil // 立即释放原始头部，不记录或保存凭据。
	c.leading = 0
	if err != nil {
		c.fail()
		return
	}
	method, _, _ := strings.Cut(line, " ")
	c.previousPost = method == http.MethodPost
	_, te := h["Transfer-Encoding"]
	cl, hasCL := h["Content-Length"]
	n, ok := knownBodyLength(cl, hasCL)
	if !ok {
		c.fail()
		return
	}
	m := framingMarker{transfer: te, hasLength: hasCL, length: n}
	if te {
		// 标准库认可的传输编码由业务拒绝；不观察任何传输编码正文。
		c.mark(m)
		c.bypass = true
		return
	}
	c.bodyLeft = n
	c.mark(m)
}

// knownBodyLength 仅接受明确且一致的长度，其余交给标准库独立处理。
func knownBodyLength(cl []string, present bool) (int64, bool) {
	if !present {
		return 0, true
	}
	if len(cl) == 0 {
		return 0, false
	}
	first := textproto.TrimString(cl[0])
	n, err := strconv.ParseUint(first, 10, 63)
	if err != nil {
		return 0, false
	}
	for _, v := range cl[1:] {
		if textproto.TrimString(v) != first {
			return 0, false
		}
	}
	return int64(n), true
}

// take 只消费当前请求标记；与标准库的解析结果不一致则永久停止观察。
func (c *framingConn) take(r *http.Request) framingMarker {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failed || c.markerCount == 0 {
		c.fail()
		return framingMarker{}
	}
	m := c.markers[0]
	c.markers[0] = c.markers[1]
	c.markers[1] = framingMarker{}
	c.markerCount--
	if m.transfer != (len(r.TransferEncoding) > 0) || !m.transfer && m.length != r.ContentLength {
		c.fail()
		return framingMarker{}
	}
	return m
}

// stop 停止观察，保留尚未交付的字节供升级后的连接读取。
func (c *framingConn) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bypass = true
	c.header = nil
	c.markerCount = 0
}

// stopFraming 在 HTTP 劫持之后关闭连接上的头部观察。
func stopFraming(nc net.Conn) {
	if o, ok := nc.(framingOwner); ok {
		o.framingObserver().stop()
	}
}

// framingTLSConn 保留 Go 1.27 标准库识别的握手与 TLS 状态接口。
// HTTP 服务仅启用 HTTP/1.x。
type framingTLSConn struct {
	*framingConn
	tls *tls.Conn
}

// ConnectionState 提供底层 TLS 握手状态。
func (c *framingTLSConn) ConnectionState() tls.ConnectionState { return c.tls.ConnectionState() }

// HandshakeContext 保留原有握手取消和超时行为。
func (c *framingTLSConn) HandshakeContext(ctx context.Context) error {
	return c.tls.HandshakeContext(ctx)
}

// Read 在协商到未启用的 ALPN 协议时返回 EOF，避免将非 HTTP/1.x 数据交给 HTTP 解析器。
func (c *framingTLSConn) Read(p []byte) (int, error) {
	switch c.tls.ConnectionState().NegotiatedProtocol {
	case "", "http/1.0", "http/1.1":
		return c.framingConn.Read(p)
	default:
		return 0, io.EOF
	}
}

type framingPlainConn struct{ *framingConn }

// CloseWrite 转发 TCP 半关闭能力。
func (c *framingPlainConn) CloseWrite() error {
	if w, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return w.CloseWrite()
	}
	return errors.ErrUnsupported
}

// ReadFrom 保留底层连接的批量写入能力。
func (c *framingPlainConn) ReadFrom(r io.Reader) (int64, error) {
	if rf, ok := c.Conn.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(struct{ io.Writer }{c.Conn}, r)
}
