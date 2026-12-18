package harness

import (
	"bufio"
	"fmt"
	"net"
	"slices"
	"strconv"
	"time"
)

// HTTPConn 是可复用的原始 HTTP 连接，用于需要在同一条连接上连发多个请求的用例
// （比如验证 keep-alive 行为）。请求按字节原样发出，不会被标准库改写。
type HTTPConn struct {
	conn            net.Conn
	br              *bufio.Reader
	host            string
	timeout         time.Duration
	id              int
	seq             int
	closedAfterBody bool
	// peer 只在双地址模式下有值：同一个用例在对端服务上的对应连接。
	peer *HTTPConn
}

// dialHTTPConn 建立到 hostPort 的 TCP 连接；timeout 同时是拨号超时和之后每次往返的读写超时。
func dialHTTPConn(hostPort string, timeout time.Duration) (*HTTPConn, error) {
	if timeout <= 0 {
		timeout = defaultHTTPClient
	}
	conn, err := (&net.Dialer{Timeout: timeout}).Dial("tcp", hostPort)
	if err != nil {
		return nil, err
	}
	return &HTTPConn{conn: conn, br: bufio.NewReader(conn), host: hostPort, timeout: timeout}, nil
}

// RoundTrip 在这条连接上发一条请求并读完响应。上一个响应如果是靠连接关闭收齐的，
// 对端已经关了连接，再发请求没有意义，直接返回明确的错误。
func (c *HTTPConn) RoundTrip(req Request) (Response, error) {
	if c.closedAfterBody {
		return Response{}, fmt.Errorf("上一个响应以连接关闭结束，这条连接不能再发请求")
	}
	c.seq++
	if err := c.conn.SetDeadline(time.Now().Add(c.timeout)); err != nil {
		return Response{}, err
	}
	if err := writeHTTPRequest(c.conn, req); err != nil {
		return Response{}, fmt.Errorf("写请求: %w", err)
	}
	method := req.Method
	if method == "" {
		method = "GET"
	}
	resp, untilEOF, err := readHTTPResponse(c.br, method)
	c.closedAfterBody = untilEOF
	return resp, err
}

// Seq 返回这条连接上已经发出的请求个数。
func (c *HTTPConn) Seq() int { return c.seq }

// Close 关闭底层连接。
func (c *HTTPConn) Close() error { return c.conn.Close() }

// defaultRequestHeaders 返回补齐 Host 和 Content-Length 之后的请求头副本：
// 没有 Host 就放在最前面，有体而没有 Content-Length 就加在最后。
// 线上发送传真实地址，金样里传 "{{host}}" 占位符，两处共用这一份逻辑，避免补头规则分叉。
func defaultRequestHeaders(h []Header, host string, bodyLen int) []Header {
	out := slices.Clone(h)
	if !hasHeader(out, "Host") {
		out = slices.Insert(out, 0, Header{Name: "Host", Value: host})
	}
	if bodyLen > 0 && !hasHeader(out, "Content-Length") {
		out = append(out, Header{Name: "Content-Length", Value: strconv.Itoa(bodyLen)})
	}
	return out
}

// cloneRequest 深拷贝 Request，避免展开变量时改到用例手里的模板。
func cloneRequest(req Request) Request {
	out := req
	out.Headers = slices.Clone(req.Headers)
	out.Body = slices.Clone(req.Body)
	out.Raw = slices.Clone(req.Raw)
	return out
}

// expandRequestVars 展开请求里的 {{变量}}：目标、原始字节、体和头的值都会展开。
func expandRequestVars(req *Request, vars *varTable) error {
	var err error
	if req.Target, err = vars.expand(req.Target); err != nil {
		return err
	}
	if req.Raw, err = vars.expandBytes(req.Raw); err != nil {
		return err
	}
	if req.Body, err = vars.expandBytes(req.Body); err != nil {
		return err
	}
	for i := range req.Headers {
		if req.Headers[i].Value, err = vars.expand(req.Headers[i].Value); err != nil {
			return err
		}
	}
	return nil
}

// prepareWireRequest 复制请求、展开变量并补齐默认头，返回可以直接发出的请求。
// 用 Raw 字节发送时不补任何头，因为 Raw 就是要原样发。
func prepareWireRequest(req Request, vars *varTable, host string) (Request, error) {
	wire := cloneRequest(req)
	if err := expandRequestVars(&wire, vars); err != nil {
		return Request{}, err
	}
	if len(wire.Raw) == 0 {
		wire.Headers = defaultRequestHeaders(wire.Headers, host, len(wire.Body))
	}
	return wire, nil
}

// doRawHTTP 对 Server 新开一条连接，发一次请求并读完响应后关闭连接。
func doRawHTTP(srv Server, req Request, vars *varTable) (Response, error) {
	hostPort := serverHostPort(srv)
	wire, err := prepareWireRequest(req, vars, hostPort)
	if err != nil {
		return Response{}, err
	}
	conn, err := dialHTTPConn(hostPort, req.Timeout)
	if err != nil {
		return Response{}, err
	}
	resp, rtErr := conn.RoundTrip(wire)
	if closeErr := conn.Close(); rtErr == nil && closeErr != nil {
		return resp, fmt.Errorf("关闭连接: %w", closeErr)
	}
	return resp, rtErr
}
