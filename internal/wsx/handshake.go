// Package wsx 实现 WebSocket 服务端能力（握手判断、101 响应、帧编码解码、收发循环），
// 供 WS-FLV、WS-TS、WS-fMP4 等直播输出复用。
//
// 没有使用 coder/websocket：官方版的握手只看 Sec-WebSocket-Key 是否非空（不检查 Upgrade、Connection、
// Sec-WebSocket-Version，key 也不要求是合法 base64），帧解码不校验任何内容，收到 PING 不回 PONG，
// 收到 CLOSE 回一个空负载的 CLOSE 就断开。这些对外可见的行为在库外封装不了，所以按官方版自己实现，约 200 行。
package wsx

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"strings"
)

const (
	// handshakeGUID 是 RFC 6455 规定的固定字符串，附在 key 后面计算 Accept。
	handshakeGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	// keyHeader 是客户端握手 key 的头名。
	keyHeader = "Sec-WebSocket-Key"
	// protocolHeader 是子协议头名，官方版整段原样回显。
	protocolHeader = "Sec-WebSocket-Protocol"
)

// ErrNotHijackable 表示响应写入器不支持接管底层连接，没法升级成 WebSocket。
var ErrNotHijackable = errors.New("wsx: 响应写入器不支持 Hijack")

// Handshake 是从升级请求里算出来的握手结果。
type Handshake struct {
	Accept   string // Sec-WebSocket-Accept 的值
	Protocol string // 客户端 Sec-WebSocket-Protocol 的整段值，为空表示没有
}

// AcceptKey 按 RFC 6455 计算（握手规定用 SHA-1，不是用于安全目的） Sec-WebSocket-Accept：key 加固定 GUID 做 SHA-1 再 base64。
// key 可以是任意文字，不要求是合法 base64（官方版同样照算）。
func AcceptKey(key string) string {
	sum := sha1.Sum([]byte(key + handshakeGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// ParseHandshake 判断请求头是不是 WebSocket 升级请求：只要 Sec-WebSocket-Key 非空就是，
// 其余头（Upgrade、Connection、Sec-WebSocket-Version）一概不检查，和官方版一致。
// 调用方只应对 GET 请求调用它：官方版只在 GET 里判断 WebSocket。
func ParseHandshake(h http.Header) (Handshake, bool) {
	key := h.Get(keyHeader)
	if key == "" {
		return Handshake{}, false
	}
	return Handshake{Accept: AcceptKey(key), Protocol: h.Get(protocolHeader)}, true
}

// Headers 返回握手响应里的头：Upgrade、Connection、Sec-WebSocket-Accept，客户端带了子协议就整段回显。
// 101 响应和官方版的 501 拒绝响应都带这些头，所以单独提供。
func (hs Handshake) Headers() http.Header {
	h := http.Header{}
	h.Set("Upgrade", "websocket")
	h.Set("Connection", "Upgrade")
	h.Set("Sec-WebSocket-Accept", hs.Accept)
	if hs.Protocol != "" {
		h.Set(protocolHeader, hs.Protocol)
	}
	return h
}

// Upgrade 接管连接并写出 101 响应（握手头加 extra 里的头），之后这条连接上跑的就是 WebSocket 帧。
// Server、Date、Cache-Control 等由调用方（HTTP 核心）通过 extra 传入；不能接管连接时返回 ErrNotHijackable，
// 此时没有写出任何响应，调用方还可以回别的响应。
func Upgrade(w http.ResponseWriter, hs Handshake, extra http.Header) (*Conn, error) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, ErrNotHijackable
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	if err := writeSwitching(conn, hs.Headers(), extra); err != nil {
		_ = conn.Close() // 尽力清理：101 都没写成，连接已经不可用
		return nil, err
	}
	return newConn(conn, rw.Reader), nil
}

// writeSwitching 把 101 响应行和全部头一次写给对端。
func writeSwitching(conn net.Conn, headers ...http.Header) error {
	var sb strings.Builder
	sb.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	for _, h := range headers {
		if err := h.Write(&sb); err != nil {
			return err
		}
	}
	sb.WriteString("\r\n")
	w := bufio.NewWriter(conn)
	if _, err := w.WriteString(sb.String()); err != nil {
		return err
	}
	return w.Flush()
}
