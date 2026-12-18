package rtmp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
)

// errNested 表示聚合消息里又嵌套了聚合消息。
var errNested = errors.New("rtmp: 聚合消息不允许嵌套")

// minControlBody 记录各类协议控制消息要求的最短消息体长度。
const (
	minAckBody    = 4
	minChunkBody  = 4
	minWinBody    = 4
	minBWBody     = 5
	minUCBody     = 2
	minUCEventLen = 4
)

// handleMessage 处理分块解析出来的一条完整消息。
func (s *session) handleMessage(m *message) error {
	return s.handleChunk(m, 0)
}

// handleChunk 先处理协议控制类消息（确认、块大小、用户控制、窗口大小、对端带宽、聚合），
// 其余消息计入收到的字节数、按窗口发送确认，再交给命令和媒体处理。depth 是聚合消息的嵌套深度。
func (s *session) handleChunk(m *message, depth int) error {
	switch m.typ {
	case msgAck:
		return needBody(m, minAckBody, "确认")
	case msgSetChunk:
		if err := needBody(m, minChunkBody, "设置块大小"); err != nil {
			return err
		}
		s.parser.chunkSizeIn = int64(binary.BigEndian.Uint32(m.body))
		return nil
	case msgUserControl:
		return s.onUserControl(m)
	case msgWinSize:
		return s.onWindowSize(m)
	case msgSetPeerBW:
		return needBody(m, minBWBody, "设置对端带宽")
	case msgAggregate:
		return s.onAggregate(m, depth)
	}
	s.bytesRecv += uint64(len(m.body))
	if s.windowSize > 0 && s.bytesRecv-s.bytesRecvLast >= uint64(s.windowSize) {
		s.bytesRecvLast = s.bytesRecv
		if err := s.sendAck(uint32(s.bytesRecv)); err != nil {
			return err
		}
	}
	return s.onMessage(m)
}

// needBody 检查消息体至少有 n 字节，不够就返回错误。
func needBody(m *message, n int, name string) error {
	if len(m.body) < n {
		return fmt.Errorf("rtmp: %s消息的数据不足", name)
	}
	return nil
}

// onWindowSize 处理对端设置的确认窗口大小：限制在 32 KB 到 1280 KB 之间。
func (s *session) onWindowSize(m *message) error {
	if err := needBody(m, minWinBody, "窗口大小"); err != nil {
		return err
	}
	s.windowSize = min(max(binary.BigEndian.Uint32(m.body), minWindowSize), maxWindowSize)
	return nil
}

// onUserControl 处理用户控制消息：Ping 请求回复 Ping 应答；StreamBegin 会改变之后控制消息使用的消息流 ID。
func (s *session) onUserControl(m *message) error {
	if err := needBody(m, minUCBody, "用户控制"); err != nil {
		return err
	}
	event := binary.BigEndian.Uint16(m.body)
	data := m.body[minUCBody:]
	if len(data) < minUCEventLen {
		if event == ucStreamBegin {
			s.log.Warn("StreamBegin 事件数据不足", "len", len(data))
			return nil
		}
		switch event {
		case ucPingRequest, ucPingResponse, ucStreamEOF, ucStreamDry:
			return fmt.Errorf("rtmp: 用户控制事件 %d 的数据不足", event)
		}
		return nil
	}
	value := binary.BigEndian.Uint32(data)
	switch event {
	case ucPingRequest:
		return s.sendUserControl(ucPingResponse, value)
	case ucStreamBegin:
		s.controlStream = value
	}
	return nil
}

// onAggregate 处理聚合消息：把里面的子消息依次当作独立消息处理，子消息的时间戳按相对差值换算。
// 聚合消息不允许嵌套；数据在某个子消息处被截断时，后面的部分直接丢弃。
func (s *session) onAggregate(m *message, depth int) error {
	if depth > 0 {
		return errNested
	}
	const subHeader = 11 // 子消息头：类型 1、长度 3、时间戳 3、时间戳高位 1、消息流 ID 3
	buf := m.body
	stamp := m.timestamp
	var latest uint32
	first := true
	for pos := 0; pos+subHeader < len(buf); {
		typ := buf[pos]
		size := int(buf[pos+1])<<16 | int(buf[pos+2])<<8 | int(buf[pos+3])
		ts := uint32(buf[pos+4])<<16 | uint32(buf[pos+5])<<8 | uint32(buf[pos+6]) | uint32(buf[pos+7])<<24
		pos += subHeader
		if pos+size+4 > len(buf) {
			break
		}
		if !first {
			stamp += ts - latest
		}
		first, latest = false, ts
		sub := &message{
			typ: typ, bodySize: size, timestamp: stamp, stream: m.stream, chunkID: m.chunkID,
			body: slices.Clone(buf[pos : pos+size]),
		}
		if err := s.handleChunk(sub, depth+1); err != nil {
			return err
		}
		pos += size + 4
	}
	return nil
}

// sendRTMP 发送一条消息：按当前块大小切块写入输出缓冲，累计发送字节数，发送量达到窗口大小时补发确认。
func (s *session) sendRTMP(typ uint8, stream uint32, payload []byte, stamp uint32, csid int) error {
	var n int
	var err error
	s.out, n, err = appendMessage(s.out, typ, stream, payload, stamp, csid, s.chunkSizeOut)
	if err != nil {
		return err
	}
	s.bytesSent += uint64(n)
	if s.windowSize > 0 && s.bytesSent-s.bytesSentLast >= uint64(s.windowSize) {
		s.bytesSentLast = s.bytesSent
		return s.sendAck(uint32(s.bytesSent))
	}
	return nil
}

// sendRequest 发送协议控制类消息：类型 1 到 6 用块流 2，其余用块流 3，消息流用当前的控制消息流 ID。
func (s *session) sendRequest(typ uint8, payload []byte) error {
	csid := chunkSystem
	if typ <= msgSetPeerBW {
		csid = chunkNetwork
	}
	return s.sendRTMP(typ, s.controlStream, payload, 0, csid)
}

// sendResponse 发送命令或数据的回复：消息流沿用最近收到的消息的消息流 ID；
// 第一次发出数据消息之后，回复使用的块流从 3 换成 4。
func (s *session) sendResponse(typ uint8, payload []byte) error {
	if typ == TypeData {
		s.dataStarted = true
	}
	csid := chunkRequestBefore
	if s.dataStarted {
		csid = chunkRequestAfter
	}
	return s.sendRTMP(typ, s.parser.nowStream, payload, 0, csid)
}

// sendAck 发送确认消息。
func (s *session) sendAck(n uint32) error {
	return s.sendRequest(msgAck, binary.BigEndian.AppendUint32(nil, n))
}

// sendWindowSize 发送窗口确认大小消息。
func (s *session) sendWindowSize(n uint32) error {
	return s.sendRequest(msgWinSize, binary.BigEndian.AppendUint32(nil, n))
}

// sendPeerBandwidth 发送设置对端带宽消息，限制类型固定为 2（动态）。
func (s *session) sendPeerBandwidth(n uint32) error {
	return s.sendRequest(msgSetPeerBW, append(binary.BigEndian.AppendUint32(nil, n), 2))
}

// sendChunkSize 发送设置块大小消息，并把之后发送使用的块大小改成新值。
func (s *session) sendChunkSize(n uint32) error {
	if err := s.sendRequest(msgSetChunk, binary.BigEndian.AppendUint32(nil, n)); err != nil {
		return err
	}
	s.chunkSizeOut = int(n)
	return nil
}

// sendUserControl 发送用户控制消息：2 字节事件类型加 4 字节事件数据。
func (s *session) sendUserControl(event uint16, data uint32) error {
	payload := binary.BigEndian.AppendUint16(nil, event)
	return s.sendRequest(msgUserControl, binary.BigEndian.AppendUint32(payload, data))
}
