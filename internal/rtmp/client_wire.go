package rtmp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/proxy"
)

const (
	// clientReadSize 限定一次网络读取的字节数，多次读取可以拼接一个大块。
	clientReadSize = 4096
	// clientDigestStart 是官方客户端使用的 schema0 摘要块起点。
	clientDigestStart = 8 + schemaSize
)

// handshake 按官方客户端的布局发送 C1，只有 vod 点播使用简单握手以兼容旧服务器。
func (c *Client) handshake(ctx context.Context, deadline time.Time) error {
	first := randomBlock(c0c1Size)
	first[0] = handshakePlain
	c1 := first[1:]
	clear(c1[:8])
	if c.publishing || !strings.HasPrefix(c.u.App, "vod") {
		copy(c1[4:8], []byte{0x80, 0, 7, 2})
		pos := clientDigestStart + digestPosition(c1[clientDigestStart:])
		copy(c1[pos:], hmacSHA256(fpKey[:fpKeyLen], withoutDigest(c1, pos)))
	}
	if _, err := c.conn.Write(first); err != nil {
		return err
	}
	if n, err := io.ReadFull(c.conn, first); err != nil {
		// 官方 HTTP 端口等完整请求头。net/http 可能在握手随机数据出现换行时提前回 400。
		// 只对拉流握手收到的 HTTP 400 短响应沿用原期限，普通 EOF 和主动取消仍走原路径。
		if !c.publishing && err == io.ErrUnexpectedEOF && httpHandshakeRejected(first[:n]) {
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			case <-time.After(time.Until(deadline)):
				return context.DeadlineExceeded
			}
		}
		return err
	}
	if first[0] != handshakePlain {
		return errHandshakeVersion
	}
	if _, err := c.conn.Write(clientResponse(first[1:])); err != nil {
		return err
	}
	_, err := io.ReadFull(c.conn, first[1:])
	return err
}

// httpHandshakeRejected 解析已经收到的握手片段，通过状态码识别错连，不再从网络读取。
func httpHandshakeRejected(data []byte) bool {
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(data)), nil)
	if err != nil {
		return false
	}
	_ = resp.Body.Close() // 尽力清理：响应来自内存里的握手片段，不需要处理正文。
	return resp.StatusCode == http.StatusBadRequest
}

// clientResponse 识别两种 S1 摘要布局；简单握手时直接把 S1 回传。
func clientResponse(s1 []byte) []byte {
	for _, block := range []int{clientDigestStart, 8} {
		pos := block + digestPosition(s1[block:])
		digest := s1[pos : pos+digestSize]
		if bytes.Equal(digest, hmacSHA256(fmsKey[:fmsKeyS1Len], withoutDigest(s1, pos))) {
			c2 := randomBlock(handshakeBlock - digestSize)
			return append(c2, hmacSHA256(hmacSHA256(fpKey, digest), c2)...)
		}
	}
	return s1
}

// clientReply 保留命令名和事务号，区分异步状态和请求应答。
type clientReply struct {
	name  string
	id    float64
	value any
}

// clientCommand 只解析需要的命令，允许非命令消息和无关通知穿过接收循环。
func clientCommand(m *message) (cmd clientReply, err error) {
	if m.typ != TypeCmd && m.typ != msgCmdAMF3 {
		return cmd, nil
	}
	d := newAMFDecoder(m.body, startPos(m.typ == msgCmdAMF3))
	if cmd.name, err = d.loadString(); err != nil {
		return cmd, err
	}
	switch cmd.name {
	case "_result", "_error", "onStatus":
		if cmd.id, err = d.loadNumber(); err != nil {
			return cmd, err
		}
		if _, err = d.loadValue(); err != nil {
			return cmd, err
		}
		cmd.value, err = d.loadValue()
	}
	return cmd, err
}

// status 依据 level 判断拒绝，让包括 BadAuth 在内的错误都能保留原始状态码。
func (cmd clientReply) status(action string) error {
	level, err := field(cmd.value, "level")
	if err != nil {
		return err
	}
	if level == "status" {
		return nil
	}
	code, err := field(cmd.value, "code")
	if err != nil {
		return err
	}
	return fmt.Errorf("%s 失败:%v %v", action, level, code)
}

// deliverClientMessage 处理流开始后的状态与元数据，解码和写入失败都交回调用方。
func (c *Client) deliverClientMessage(m *message, sink proxy.MediaSink) error {
	if sink != nil && (m.typ == TypeData || m.typ == msgDataAMF3) {
		d := newAMFDecoder(m.body, startPos(m.typ == msgDataAMF3))
		name, err := d.loadString()
		if err == nil && name == "@setDataFrame" {
			name, err = d.loadString()
		}
		if err != nil || name != "onMetaData" {
			return err
		}
		meta, err := d.loadValue()
		if err != nil {
			return err
		}
		duration, err := field(meta, "duration")
		if err != nil {
			return err
		}
		if seconds, ok := duration.(float64); ok && seconds >= 0 && seconds*1000 <= math.MaxUint32 {
			c.durationMS.Store(uint32(seconds * 1000))
		}
		return sink.SetMetaData(meta)
	}
	cmd, err := clientCommand(m)
	if err != nil {
		return err
	}
	if cmd.name == "onStatus" && m.stream == c.streamID && !c.publishing && c.playbackStatus(cmd) {
		return nil
	}
	if cmd.name == "onStatus" || cmd.name == "_error" {
		return cmd.status("onStatus")
	}
	return nil
}

// playbackStatus 只消费对应控制的通知。暂停和定位被拒后保持原状态，恢复或播放失败仍交回读循环。
// 按事务号查找的复杂度为 O(n)，每个连接最多保留 maxPendingControls 条未确认命令。
func (c *Client) playbackStatus(cmd clientReply) bool {
	level, err := field(cmd.value, "level")
	if err != nil {
		return false
	}
	code, err := field(cmd.value, "code")
	if err != nil {
		return false
	}
	c.controlMu.Lock()
	defer c.controlMu.Unlock()
	index := slices.IndexFunc(c.pending, func(req playbackRequest) bool {
		return cmd.id == 0 || cmd.id == float64(req.id)
	})
	if index < 0 {
		return false
	}
	req := c.pending[index]
	prefix := "NetStream." + req.action
	switch {
	case level == "status" && code == prefix+".Notify":
		if req.action != "Seek" {
			c.paused.Store(req.action == "Pause")
		}
	case level == "error" && req.action != "Unpause" && code == prefix+".Failed":
		// 直播源不支持控制时仍会继续发送媒体。
	default:
		return false
	}
	c.pending = slices.Delete(c.pending, index, index+1)
	return true
}

// writeMessage 按五个 RTMP 消息字段组包，串行发送以免控制消息和媒体包交错。
func (c *Client) writeMessage(typ uint8, stream uint32, payload []byte, stamp uint32, csid int) error {
	data, _, err := appendMessage(nil, typ, stream, payload, stamp, csid, c.chunkOut)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.streaming {
		if err := c.conn.SetWriteDeadline(time.Now().Add(clientTimeout)); err != nil {
			return err
		}
	}
	_, err = c.conn.Write(data)
	return err
}

// writeControl 把分块、窗口确认和心跳放到独立的控制通道。
func (c *Client) writeControl(typ byte, payload []byte) error {
	return c.writeMessage(typ, streamControl, payload, 0, chunkNetwork)
}

// readNextMessage 优先交付已解出的消息，避免最后一次读取同时返回数据和 EOF 时丢包。
func (c *Client) readNextMessage() (*message, error) {
	for len(c.msgQueue) == 0 {
		if c.readErr != nil {
			return nil, c.readErr
		}
		if len(c.in) > maxParseBuffer {
			return nil, errors.New("rtmp: 接收缓存超限")
		}
		var buf [clientReadSize]byte
		n, err := c.conn.Read(buf[:])
		c.readErr = err
		c.in = append(c.in, buf[:n]...)
		used, err := c.parser.parse(c.in, c.dispatch)
		if err != nil {
			return nil, err
		}
		c.in = c.in[used:]
	}
	m := c.msgQueue[0]
	c.msgQueue = c.msgQueue[1:]
	return m, nil
}

// dispatch 立即处理控制包，确保后续同批数据按新的块大小解析。
func (c *Client) dispatch(m *message) error {
	switch m.typ {
	case msgSetChunk:
		if err := needBody(m, minChunkBody, "设置块大小"); err != nil {
			return err
		}
		size := binary.BigEndian.Uint32(m.body)
		if size == 0 {
			return errors.New("rtmp: 无效块大小")
		}
		c.parser.chunkSizeIn = int64(size)
	case msgWinSize:
		if err := needBody(m, minWinBody, "窗口大小"); err != nil {
			return err
		}
		c.window = uint64(min(max(binary.BigEndian.Uint32(m.body), minWindowSize), maxWindowSize))
	case msgAck:
		return needBody(m, minAckBody, "确认")
	case msgSetPeerBW:
		return needBody(m, minBWBody, "设置对端带宽")
	case msgUserControl:
		return c.handlePing(m)
	default:
		c.msgQueue = append(c.msgQueue, m)
		c.received += uint64(len(m.body))
		if c.window > 0 && c.received-c.acked >= c.window {
			c.acked = c.received
			return c.writeControl(msgAck, binary.BigEndian.AppendUint32(nil, uint32(c.received)))
		}
	}
	return nil
}

// handlePing 按请求原样回送时间字段，防止长连接被误判为空闲。
func (c *Client) handlePing(m *message) error {
	if err := needBody(m, minUCBody, "用户控制"); err != nil {
		return err
	}
	if binary.BigEndian.Uint16(m.body) == ucPingRequest {
		if err := needBody(m, minUCBody+minUCEventLen, "Ping"); err != nil {
			return err
		}
		reply := binary.BigEndian.AppendUint16(nil, ucPingResponse)
		return c.writeControl(msgUserControl, append(reply, m.body[minUCBody:minUCBody+minUCEventLen]...))
	}
	return nil
}
