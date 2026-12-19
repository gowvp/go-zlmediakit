// Package wsclient 实现 WebSocket 客户端：握手、二进制与文本帧收发，基于 coder/websocket。
package wsclient

import (
	"context"
	"fmt"
	"net/http"

	"github.com/coder/websocket"
)

// Conn 是对外暴露的 WebSocket 客户端连接。
type Conn struct {
	c *websocket.Conn
}

// DialOptions 控制握手时的额外请求头与子协议。
type DialOptions struct {
	Header   http.Header
	Protocol string // Sec-WebSocket-Protocol 单值
}

// Dial 与服务端完成 WebSocket 握手并返回连接；ctx 取消会中断握手或后续读写。
func Dial(ctx context.Context, url string, opt DialOptions) (*Conn, *http.Response, error) {
	var sub []string
	if opt.Protocol != "" {
		sub = []string{opt.Protocol}
	}
	c, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader:      opt.Header,
		Subprotocols:    sub,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return nil, resp, err
	}
	return &Conn{c: c}, resp, nil
}

// Read 读一帧，返回消息类型与负载；对端关闭时返回错误。
func (c *Conn) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	return c.c.Read(ctx)
}

// Write 写一帧（文本或二进制）。
func (c *Conn) Write(ctx context.Context, typ websocket.MessageType, data []byte) error {
	return c.c.Write(ctx, typ, data)
}

// Close 发送关闭帧并关闭连接；code 为 websocket 状态码。
func (c *Conn) Close(code websocket.StatusCode, reason string) error {
	err := c.c.Close(code, reason)
	if err != nil {
		return fmt.Errorf("wsclient: 关闭连接: %w", err)
	}
	return nil
}

// Ping 发送 ping 并等待 pong（由库处理）。
func (c *Conn) Ping(ctx context.Context) error {
	return c.c.Ping(ctx)
}
