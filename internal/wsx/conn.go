package wsx

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"sync"
)

var (
	// ErrPeerClosed 表示对端发来了 CLOSE 帧，服务端已回应并断开连接。
	ErrPeerClosed = errors.New("wsx: 对端发来 CLOSE 帧")
	// ErrConnClosed 表示连接已经被本端关闭。
	ErrConnClosed = errors.New("wsx: 连接已关闭")
)

// Conn 是升级成功后的 WebSocket 连接。写入可以被多个 goroutine 同时调用，读（Serve）只应由一个 goroutine 运行。
type Conn struct {
	nc     net.Conn
	r      io.Reader // 读方向：可能带着握手时已经缓冲的数据
	wmu    sync.Mutex
	closed bool   // 受 wmu 保护
	sent   uint64 // 和帧写入一起加锁，含服务端发送的帧头。
}

// NewConn 从已完成的 HTTP 升级连接创建 WebSocket；r 里可能含有握手后已读到的后续字节。
func NewConn(nc net.Conn, r io.Reader) *Conn {
	return &Conn{nc: nc, r: r}
}

// newConn 是 NewConn 的别名，包内测试沿用旧名字。
func newConn(nc net.Conn, r io.Reader) *Conn { return NewConn(nc, r) }

// WriteBinary 发送一个二进制帧：FIN=1、RSV=0、不掩码。空负载只发帧头。
func (c *Conn) WriteBinary(p []byte) error {
	return c.writeFrame(OpBinary, p)
}

// WriteBinaryCount observes bytes actually written for the binary frame, including its header.
// WriteBinaryCount 发送二进制帧并报告实际写出的字节。
func (c *Conn) WriteBinaryCount(p []byte, count func(int)) error {
	return c.writeFrameCount(OpBinary, p, count)
}

// WriteClose 发送 CLOSE 帧：负载是两字节大端状态码加原因文字。官方版用它在直播连接上报告错误（状态码取 HTTP 状态码）。
func (c *Conn) WriteClose(code uint16, reason string) error {
	p := binary.BigEndian.AppendUint16(make([]byte, 0, 2+len(reason)), code)
	return c.writeFrame(OpClose, append(p, reason...))
}

// writeFrame 把帧头和负载在同一把锁内连续写出，保证并发写入的帧不会交错。
// 帧头和负载分两次写：负载可能很大（几十 KB 的 FLV 数据），不为了合并成一次写而复制它。
func (c *Conn) writeFrame(op byte, p []byte) error { return c.writeFrameCount(op, p, nil) }

// writeFrameCount 组装帧头并按实际成功写入长度返回。
func (c *Conn) writeFrameCount(op byte, p []byte, count func(int)) error {
	var buf [maxHeaderLen]byte
	head := AppendHeader(buf[:0], Header{Fin: true, Opcode: op, Len: uint64(len(p))})
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed {
		return ErrConnClosed
	}
	// 和官方编码出口一致，计入交给连接发送的完整帧。
	c.sent += uint64(len(head) + len(p))
	n, err := c.nc.Write(head)
	if count != nil {
		count(n)
	}
	if err != nil {
		return err
	}
	if len(p) == 0 {
		return nil
	}
	n, err = c.nc.Write(p)
	if count != nil {
		count(n)
	}
	return err
}

// Close 关闭连接，可以重复调用，只有第一次真正关闭；之后的写入返回 ErrConnClosed。
func (c *Conn) Close() error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	return c.nc.Close()
}

// Serve 读取并处理对端发来的帧，直到出错或收到 CLOSE，行为和官方版一致：
// 负载一律流式丢弃（不整帧读进内存，所以没有长度上限也不占内存）；除 CLOSE 外的帧（包括 PING，不回 PONG）都忽略；
// 收到 CLOSE 回一个空负载的 CLOSE 帧，关闭连接，返回 ErrPeerClosed。
// 对端在帧边界上正常结束返回 io.EOF，帧中间结束返回 io.ErrUnexpectedEOF，其他读错误原样返回。
func (c *Conn) Serve() error {
	for {
		h, err := ReadHeader(c.r)
		if err != nil {
			return err
		}
		if _, err := io.CopyN(io.Discard, c.r, int64(min(h.Len, math.MaxInt64))); err != nil {
			return unexpected(err)
		}
		if h.Opcode == OpClose {
			_ = c.writeFrame(OpClose, nil) // 尽力清理：对端可能已经走了，回不回都要断开
			_ = c.Close()                  // 尽力清理：断开连接，错误对调用方没有意义
			return ErrPeerClosed
		}
	}
}

// unexpected 把负载读取中途遇到的结束统一成 io.ErrUnexpectedEOF，其他错误原样返回。
func unexpected(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// SentBytes 返回握手之后送出的完整帧字节数，让直播结束时也能计入 CLOSE 应答。
func (c *Conn) SentBytes() uint64 {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.sent
}
