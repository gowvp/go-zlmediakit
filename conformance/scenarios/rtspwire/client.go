// Package rtspwire 是对照测试用的原始 RTSP 客户端：直接收发字节，不做任何容错和补全，
// 用来给官方版和 Go 版发畸形、粘包、半包的报文，观察状态码和连接是否断开。
package rtspwire

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	// maxResponseHeader 是读响应头时允许的最大字节数，防止对端乱发数据把测试撑住。
	maxResponseHeader = 64 * 1024
	// maxResponseBody 是读响应体时允许的最大字节数。
	maxResponseBody = 1 << 20
	// dialTimeout 是建立连接的最长时间。
	dialTimeout = 5 * time.Second
)

// Client 是一条到 RTSP 服务的 TCP 连接。
type Client struct {
	conn net.Conn
	r    *bufio.Reader
}

// Response 是读到的一个 RTSP 响应：状态码、状态文字、头部（保持收到的顺序和原样拼写）和正文。
type Response struct {
	Version string
	Status  int
	Reason  string
	Headers [][2]string
	Body    string
}

// Dial 连接到 addr（形如 127.0.0.1:554）。
func Dial(addr string) (*Client, error) {
	conn, err := net.DialTimeout("tcp", addr, dialTimeout)
	if err != nil {
		return nil, err
	}
	return &Client{conn: conn, r: bufio.NewReader(conn)}, nil
}

// Close 关闭连接。
func (c *Client) Close() error { return c.conn.Close() }

// SetReadBuffer 缩小这条连接的内核接收缓冲，用来模拟读得很慢、很快就把对端发送缓冲顶满的客户端。
func (c *Client) SetReadBuffer(n int) error {
	tcp, ok := c.conn.(*net.TCPConn)
	if !ok {
		return errors.New("不是 TCP 连接")
	}
	return tcp.SetReadBuffer(n)
}

// Write 原样写出 b，不补任何字节。
func (c *Client) Write(b []byte) error {
	_, err := c.conn.Write(b)
	return err
}

// ReadResponse 在 timeout 内读一个 RTSP 响应（状态行、头部、按 Content-Length 读正文）。
// 对端关闭连接返回 io.EOF（或带 EOF 的错误），超时返回的错误满足 net.Error 的 Timeout()。
func (c *Client) ReadResponse(timeout time.Duration) (*Response, error) {
	if err := c.conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return nil, err
	}
	line, err := c.readLine()
	if err != nil {
		return nil, err
	}
	resp, err := parseStatusLine(line)
	if err != nil {
		return nil, err
	}
	total := len(line)
	for {
		l, err := c.readLine()
		if err != nil {
			return nil, err
		}
		if total += len(l); total > maxResponseHeader {
			return nil, errors.New("rtspwire: 响应头过长")
		}
		if l == "\r\n" || l == "\n" {
			break
		}
		resp.Headers = append(resp.Headers, splitHeader(l))
	}
	return resp, c.readBody(resp)
}

// readLine 读一行（含行尾）。
func (c *Client) readLine() (string, error) {
	return c.r.ReadString('\n')
}

// readBody 按 Content-Length 读正文。
func (c *Client) readBody(resp *Response) error {
	n, ok := resp.contentLength()
	if !ok || n == 0 {
		return nil
	}
	if n < 0 || n > maxResponseBody {
		return fmt.Errorf("rtspwire: Content-Length %d 不合理", n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(c.r, buf); err != nil {
		return err
	}
	resp.Body = string(buf)
	return nil
}

// IsClosed 在 timeout 内等对端关闭连接：读到 EOF 或连接被重置返回 true，等满 timeout 没有关闭返回 false。
// 读到的多余数据会被丢弃（用来确认连接是否还活着，不关心内容）。
func (c *Client) IsClosed(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	buf := make([]byte, 4096)
	for {
		if err := c.conn.SetReadDeadline(deadline); err != nil {
			return true
		}
		if _, err := c.r.Read(buf); err != nil {
			var ne net.Error
			return !(errors.As(err, &ne) && ne.Timeout())
		}
	}
}

// parseStatusLine 解析形如 "RTSP/1.0 200 OK" 的状态行。
func parseStatusLine(line string) (*Response, error) {
	parts := strings.SplitN(strings.TrimRight(line, "\r\n"), " ", 3)
	if len(parts) < 2 {
		return nil, fmt.Errorf("rtspwire: 状态行不合法: %q", line)
	}
	code, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, fmt.Errorf("rtspwire: 状态码不是数字: %q", line)
	}
	r := &Response{Version: parts[0], Status: code}
	if len(parts) == 3 {
		r.Reason = parts[2]
	}
	return r, nil
}

// splitHeader 把 "Name: value" 拆成两段，名字和值各去掉两端空白，名字保持收到的大小写。
func splitHeader(line string) [2]string {
	name, value, _ := strings.Cut(strings.TrimRight(line, "\r\n"), ":")
	return [2]string{strings.TrimSpace(name), strings.TrimSpace(value)}
}

// Header 返回第一个名字（忽略大小写）匹配的头部值。
func (r *Response) Header(name string) (string, bool) {
	for _, h := range r.Headers {
		if strings.EqualFold(h[0], name) {
			return h[1], true
		}
	}
	return "", false
}

// contentLength 解析 Content-Length 头。
func (r *Response) contentLength() (int, bool) {
	v, ok := r.Header("Content-Length")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	return n, err == nil
}

// Request 拼一个 RTSP 请求报文：请求行、CSeq、其余头部（按给定顺序）、Content-Length（有正文时）、空行和正文。
func Request(method, url string, cseq int, headers [][2]string, body string) []byte {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s %s RTSP/1.0\r\nCSeq: %d\r\n", method, url, cseq)
	for _, h := range headers {
		fmt.Fprintf(&sb, "%s: %s\r\n", h[0], h[1])
	}
	if body != "" {
		fmt.Fprintf(&sb, "Content-Length: %d\r\n", len(body))
	}
	sb.WriteString("\r\n")
	sb.WriteString(body)
	return []byte(sb.String())
}
