package rtmp

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// RTMP 消息类型。
const (
	msgSetChunk    = 1
	msgAck         = 3
	msgUserControl = 4
	msgWinSize     = 5
	msgSetPeerBW   = 6
	msgDataAMF3    = 15
	msgCmdAMF3     = 17
	msgAggregate   = 22

	// TypeAudio 是音频消息的类型号。
	TypeAudio = 8
	// TypeVideo 是视频消息的类型号。
	TypeVideo = 9
	// TypeData 是 AMF0 数据消息（比如 onMetaData）的类型号。
	TypeData = 18
	// TypeCmd 是 AMF0 命令消息的类型号。
	TypeCmd = 20
)

// 用户控制消息的事件类型。
const (
	ucStreamBegin  = 0
	ucStreamEOF    = 1
	ucStreamDry    = 2
	ucPingRequest  = 6
	ucPingResponse = 7
)

// 分块和流的固定取值。
const (
	// defaultChunkSize 是连接刚建立时双方默认的块大小。
	defaultChunkSize = 128

	// streamControl 是控制消息使用的消息流 ID。
	streamControl = 0

	// streamMedia 是 createStream 回复里告诉客户端的、媒体数据使用的消息流 ID。
	streamMedia = 1

	// chunkNetwork 是协议控制消息（类型 1 到 6）使用的块流 ID。
	chunkNetwork = 2

	// chunkSystem 是其余控制消息使用的块流 ID。
	chunkSystem = 3

	// chunkRequestBefore 是命令回复在发出第一条数据消息之前使用的块流 ID。
	chunkRequestBefore = 3

	// chunkRequestAfter 是命令回复在发出第一条数据消息之后使用的块流 ID，元数据消息也用它。
	chunkRequestAfter = 4

	// chunkAudio 是转发音频使用的块流 ID。
	chunkAudio = 6

	// chunkVideo 是转发视频使用的块流 ID。
	chunkVideo = 7

	// maxChunkStreamID 是能用一个字节的基本块头表示的最大块流 ID，服务端发送时不使用更大的。
	maxChunkStreamID = 63

	// extendedStamp 是 24 位时间戳字段里表示“后面还有 4 字节扩展时间戳”的取值，
	// 发送时时间戳大于等于它就使用扩展时间戳。
	extendedStamp = 0xFFFFFF

	// maxParseBuffer 是协议解析最多缓存的未处理数据量：上一次处理完仍有超过这么多字节无法解析时，
	// 下一次收到数据就断开连接。
	maxParseBuffer = 4 * 1024 * 1024

	// minWindowSize 和 maxWindowSize 是对端设置的确认窗口大小的取值范围，超出范围按边界处理：
	// 太小会让服务端每收到一点数据就发确认，太大会让对端以为服务端没响应。
	minWindowSize = 32 * 1024
	maxWindowSize = 1280 * 1024

	// serverChunkSize 是 connect 之后服务端发送使用的块大小。
	serverChunkSize = 60000

	// serverWindowSize 是 connect 之后服务端告诉客户端的窗口大小和对端带宽。
	serverWindowSize = 5000000
)

// headerLengths 按块头格式（0 到 3）给出基本块头加消息头的长度。
var headerLengths = [4]int{12, 8, 4, 1}

// errBadBodySize 表示一条消息已经收到的数据比它声明的长度还多。
var errBadBodySize = errors.New("rtmp: 非法的消息长度")

// message 是一条 RTMP 消息，也用来保存分块解析时还没收齐的那一条。
type message struct {
	absStamp  bool   // 这条消息的时间戳是绝对值（块头格式 0）还是相对上一条的差值
	typ       uint8  // 消息类型
	timestamp uint32 // 收齐后换算出的绝对时间戳
	tsField   uint32 // 最近一个块头里的 24 位时间戳字段
	stream    uint32 // 消息流 ID
	chunkID   uint32 // 块流 ID
	bodySize  int    // 消息体声明的总长度
	body      []byte // 已经收到的消息体
}

// inherit 从同一块流上的上一条消息继承块头里可以省略的字段，块头格式 1、2、3 就靠它补全。
func (m *message) inherit(prev *message) {
	m.absStamp = prev.absStamp
	m.stream = prev.stream
	m.bodySize = prev.bodySize
	m.typ = prev.typ
	m.tsField = prev.tsField
	m.timestamp = prev.timestamp
}

// chunkStream 是一个块流 ID 上的解析状态：正在收的消息和上一条收齐的消息。
type chunkStream struct {
	now  *message
	last *message
}

// chunkParser 把字节流解析成 RTMP 消息，行为（包括各种边界和怪癖）和官方版一致。
type chunkParser struct {
	chunkSizeIn int64                   // 对端告诉我们的块大小，不做任何校验
	streams     map[uint32]*chunkStream // 按块流 ID 保存的解析状态
	nowStream   uint32                  // 最近一条收齐的消息的消息流 ID，命令回复沿用它
}

// newChunkParser 创建解析器，块大小用默认值。
func newChunkParser() *chunkParser {
	return &chunkParser{chunkSizeIn: defaultChunkSize, streams: map[uint32]*chunkStream{}}
}

// parse 从 buf 开头尽量多地解析出完整的块，每收齐一条非空消息就调用 dispatch，返回已经消耗的字节数。
// 数据不够解析下一个块时停下并返回，调用方保留剩余字节，等更多数据到达后从头再来；
// 这一次解析过程中对状态的修改是幂等的，重新解析同一个块不会出错。
func (p *chunkParser) parse(buf []byte, dispatch func(*message) error) (int, error) {
	consumed := 0
	for consumed < len(buf) {
		n, err := p.parseChunk(buf[consumed:], dispatch)
		if err != nil || n == 0 {
			return consumed, err
		}
		consumed += n
	}
	return consumed, nil
}

// basicHeader 解析块基本头，返回格式、块流 ID 和块流 ID 扩展字节数；数据不够时 ok 为 false。
func basicHeader(b []byte) (format int, csid uint32, ext int, ok bool) {
	format, csid = int(b[0]>>6), uint32(b[0]&0x3f)
	switch csid {
	case 0:
		if len(b) < 2 {
			return 0, 0, 0, false
		}
		return format, 64 + uint32(b[1]), 1, true
	case 1:
		if len(b) < 3 {
			return 0, 0, 0, false
		}
		return format, 64 + uint32(b[2])<<8 + uint32(b[1]), 2, true
	}
	return format, csid, 0, true
}

// parseChunk 解析 b 开头的一个块，返回消耗的字节数；数据不够时返回 0。
func (p *chunkParser) parseChunk(b []byte, dispatch func(*message) error) (int, error) {
	format, csid, ext, ok := basicHeader(b)
	headerLen := headerLengths[format]
	if !ok || len(b) < headerLen+ext {
		return 0, nil
	}
	st, cur := p.current(csid)
	cur.chunkID = csid
	fillHeader(cur, b[ext:], headerLen)

	stamp := cur.tsField
	if cur.tsField == extendedStamp {
		if len(b) < headerLen+ext+4 {
			return 0, nil
		}
		stamp = binary.BigEndian.Uint32(b[ext+headerLen:])
		ext += 4
	}
	if cur.bodySize < len(cur.body) {
		return 0, errBadBodySize
	}
	more := int(min(p.chunkSizeIn, int64(cur.bodySize-len(cur.body))))
	total := headerLen + ext + more
	if len(b) < total {
		return 0, nil
	}
	cur.body = append(cur.body, b[headerLen+ext:total]...)
	if len(cur.body) == cur.bodySize {
		p.complete(st, cur, stamp)
		if cur.bodySize > 0 {
			return total, dispatch(cur)
		}
	}
	return total, nil
}

// current 返回块流 csid 上正在组装的消息；没有就新建一条，并让它继承这个块流上一条消息的字段，
// 这样格式 1、2、3 的块头省略掉的部分自然沿用上一条的值。
func (p *chunkParser) current(csid uint32) (*chunkStream, *message) {
	st := p.streams[csid]
	if st == nil {
		st = &chunkStream{}
		p.streams[csid] = st
	}
	if st.now == nil {
		st.now = &message{}
		if st.last != nil {
			st.now.inherit(st.last)
		}
		st.now.absStamp = false
	}
	return st, st.now
}

// fillHeader 把块头里出现的字段写进 cur：格式 0 带全部字段，格式 1 缺消息流 ID，格式 2 只有时间戳，格式 3 什么都没有。
func fillHeader(cur *message, b []byte, headerLen int) {
	if headerLen >= 12 {
		cur.absStamp = true
		cur.stream = binary.LittleEndian.Uint32(b[8:12])
	}
	if headerLen >= 8 {
		cur.bodySize = int(b[4])<<16 | int(b[5])<<8 | int(b[6])
		cur.typ = b[7]
	}
	if headerLen >= 4 {
		cur.tsField = uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	}
}

// complete 在一条消息收齐时更新解析状态：记下消息流 ID，换算绝对时间戳，把它登记为这个块流的上一条消息。
func (p *chunkParser) complete(st *chunkStream, cur *message, stamp uint32) {
	p.nowStream = cur.stream
	if cur.absStamp {
		cur.timestamp = stamp
	} else {
		cur.timestamp += stamp
	}
	st.last = cur
	st.now = nil
}

// appendMessage 把一条消息按 chunkSize 切块，追加到 dst 后面；返回追加后的切片和这条消息占用的总字节数。
// 每条消息的第一块用格式 0 的块头，后续块用格式 3；时间戳达到 0xFFFFFF 时每一块都带 4 字节扩展时间戳。
func appendMessage(dst []byte, typ uint8, stream uint32, payload []byte, stamp uint32, csid, chunkSize int) ([]byte, int, error) {
	if csid < 2 || csid > maxChunkStreamID {
		return dst, 0, fmt.Errorf("rtmp: 不支持发送块流 ID %d", csid)
	}
	ext := stamp >= extendedStamp
	field := stamp
	if ext {
		field = extendedStamp
	}
	start := len(dst)
	dst = append(dst, byte(csid), byte(field>>16), byte(field>>8), byte(field),
		byte(len(payload)>>16), byte(len(payload)>>8), byte(len(payload)), typ)
	dst = binary.LittleEndian.AppendUint32(dst, stream)
	for offset := 0; offset < len(payload); {
		if offset > 0 {
			dst = append(dst, 0xC0|byte(csid))
		}
		if ext {
			dst = binary.BigEndian.AppendUint32(dst, stamp)
		}
		n := min(chunkSize, len(payload)-offset)
		dst = append(dst, payload[offset:offset+n]...)
		offset += n
	}
	return dst, len(dst) - start, nil
}
