package rtmpwire

import (
	"encoding/binary"
)

// RTMP 消息类型编号，来自 RTMP 规范。
const (
	TypeSetChunkSize = 1
	TypeAbort        = 2
	TypeAck          = 3
	TypeUserControl  = 4
	TypeWinAckSize   = 5
	TypePeerBW       = 6
	TypeAudio        = 8
	TypeVideo        = 9
	TypeDataAMF3     = 15
	TypeSharedAMF3   = 16
	TypeCmdAMF3      = 17
	TypeData         = 18
	TypeSharedObject = 19
	TypeCmd          = 20
	TypeAggregate    = 22
)

// 用户控制消息的事件类型。
const (
	EventStreamBegin = 0
	EventStreamEOF   = 1
	EventStreamDry   = 2
	EventSetBuffer   = 3
	EventRecorded    = 4
	EventPingRequest = 6
	EventPingReply   = 7
)

const (
	// DefaultChunkSize 是连接建立时双方默认的块大小。
	DefaultChunkSize = 128

	// extTimestampMarker 是时间戳字段写满 3 字节时表示“后面还有 4 字节扩展时间戳”的取值。
	extTimestampMarker = 0xFFFFFF
)

// Msg 是一条完整的 RTMP 消息。
type Msg struct {
	Type      uint8
	Stream    uint32
	Timestamp uint32
	Payload   []byte
}

// BasicHeader 编码块基本头：fmt 占高 2 位，块流 ID 2～63 用 1 字节，64～319 用 2 字节，320～65599 用 3 字节。
func BasicHeader(fmtBits byte, csid uint32) []byte {
	f := fmtBits << 6
	switch {
	case csid < 64:
		return []byte{f | byte(csid)}
	case csid < 320:
		return []byte{f, byte(csid - 64)}
	default:
		v := csid - 64
		return []byte{f | 1, byte(v), byte(v >> 8)}
	}
}

// be24 把 v 写成 3 字节大端。
func be24(v uint32) []byte { return []byte{byte(v >> 16), byte(v >> 8), byte(v)} }

// be32 把 v 写成 4 字节大端。
func be32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}

// le32 把 v 写成 4 字节小端（消息流 ID 用小端）。
func le32(v uint32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, v)
	return b
}

// tsField 返回时间戳字段的 3 字节取值和是否需要扩展时间戳。
func tsField(ts uint32) (uint32, bool) {
	if ts >= extTimestampMarker {
		return extTimestampMarker, true
	}
	return ts, false
}

// Fmt0Header 编码 fmt0 块头（含必要的扩展时间戳）：绝对时间戳、消息长度、类型、消息流 ID 都在里面。
func Fmt0Header(csid, ts, size uint32, typ uint8, stream uint32) []byte {
	field, ext := tsField(ts)
	out := Cat(BasicHeader(0, csid), be24(field), be24(size), []byte{typ}, le32(stream))
	if ext {
		out = append(out, be32(ts)...)
	}
	return out
}

// Fmt1Header 编码 fmt1 块头：时间戳增量、消息长度、类型。
func Fmt1Header(csid, delta, size uint32, typ uint8) []byte {
	field, ext := tsField(delta)
	out := Cat(BasicHeader(1, csid), be24(field), be24(size), []byte{typ})
	if ext {
		out = append(out, be32(delta)...)
	}
	return out
}

// Fmt2Header 编码 fmt2 块头：只有时间戳增量。
func Fmt2Header(csid, delta uint32) []byte {
	field, ext := tsField(delta)
	out := Cat(BasicHeader(2, csid), be24(field))
	if ext {
		out = append(out, be32(delta)...)
	}
	return out
}

// Fmt3Header 编码 fmt3 块头：只有基本头；ext 为真时再带 4 字节扩展时间戳（上一块的时间戳字段是 0xFFFFFF 时必须带）。
func Fmt3Header(csid uint32, ext bool, ts uint32) []byte {
	out := BasicHeader(3, csid)
	if ext {
		out = append(out, be32(ts)...)
	}
	return out
}

// Chunks 把一条消息切成块：首块用 fmt0，后续块用 fmt3；时间戳要扩展时每个后续块也带扩展时间戳。
func Chunks(m Msg, csid uint32, chunkSize int) []byte {
	out := Fmt0Header(csid, m.Timestamp, uint32(len(m.Payload)), m.Type, m.Stream)
	_, ext := tsField(m.Timestamp)
	for off := 0; ; {
		end := min(off+chunkSize, len(m.Payload))
		out = append(out, m.Payload[off:end]...)
		off = end
		if off >= len(m.Payload) {
			return out
		}
		out = append(out, Fmt3Header(csid, ext, m.Timestamp)...)
	}
}

// Message 是从服务端字节流里还原出来的一条消息。
type Message struct {
	CSID    uint32
	Type    uint8
	Stream  uint32
	TS      uint32
	Payload []byte
}

// chunkCtx 是一个块流 ID 上的解析状态。
type chunkCtx struct {
	ts       uint32
	delta    uint32
	length   int
	typ      uint8
	stream   uint32
	ext      bool
	payload  []byte
	received int
	started  bool
}

// chunkReader 按 RTMP 规范把服务端发来的字节流还原成消息，块大小跟随服务端发来的 Set Chunk Size。
type chunkReader struct {
	buf       []byte
	chunkSize int
	ctx       map[uint32]*chunkCtx
}

// newChunkReader 创建块读取器，块大小从默认值开始。
func newChunkReader() *chunkReader {
	return &chunkReader{chunkSize: DefaultChunkSize, ctx: map[uint32]*chunkCtx{}}
}

// Feed 追加新收到的字节，返回其中新完成的消息；不完整的块留在缓冲里等下一次。
func (r *chunkReader) Feed(data []byte) []Message {
	r.buf = append(r.buf, data...)
	var out []Message
	for {
		m, done, ok := r.step()
		if !ok {
			return out
		}
		if done {
			out = append(out, m)
		}
	}
}

// Pending 返回还没解析完的字节数。
func (r *chunkReader) Pending() int { return len(r.buf) }

// step 尝试解析一个块；ok 为假表示数据不够，done 为真表示这个块让一条消息完整了。
// 块没有收全时不改动任何上下文，下一次拿到更多数据后会从头重新解析。
func (r *chunkReader) step() (m Message, done, ok bool) {
	b := r.buf
	if len(b) == 0 {
		return Message{}, false, false
	}
	f, csid, n, have := parseBasic(b)
	if !have {
		return Message{}, false, false
	}
	c := r.ctx[csid]
	if c == nil {
		c = &chunkCtx{}
		r.ctx[csid] = c
	}
	h, hn, ok := c.parseHeader(f, b[n:])
	if !ok {
		return Message{}, false, false
	}
	need := min(r.chunkSize, h.length-c.received)
	total := n + hn + need
	if len(b) < total {
		return Message{}, false, false
	}
	c.commit(h)
	c.payload = append(c.payload, b[n+hn:total]...)
	c.received += need
	r.buf = b[total:]
	if c.received < c.length {
		return Message{}, false, true
	}
	m = Message{CSID: csid, Type: c.typ, Stream: c.stream, TS: c.ts, Payload: c.payload}
	c.payload, c.received, c.started = nil, 0, false
	if m.Type == TypeSetChunkSize && len(m.Payload) >= 4 {
		r.chunkSize = int(binary.BigEndian.Uint32(m.Payload))
	}
	return m, true, true
}

// parseBasic 解析块基本头，返回 fmt、块流 ID、基本头长度；数据不够时 have 为假。
func parseBasic(b []byte) (f byte, csid uint32, n int, have bool) {
	f = b[0] >> 6
	switch low := uint32(b[0] & 0x3f); low {
	case 0:
		if len(b) < 2 {
			return 0, 0, 0, false
		}
		return f, 64 + uint32(b[1]), 2, true
	case 1:
		if len(b) < 3 {
			return 0, 0, 0, false
		}
		return f, 64 + uint32(b[1]) + uint32(b[2])<<8, 3, true
	default:
		return f, low, 1, true
	}
}

// chunkHeader 是一个块头解析出来的结果（还没写进上下文）。
type chunkHeader struct {
	f      byte
	ts     uint32
	ext    bool
	length int
	typ    uint8
	stream uint32
}

// parseHeader 按 fmt 解析消息头，返回结果和消息头（含扩展时间戳）占用的字节数；数据不够时 ok 为假。
// 这一步只读不写，上下文由 commit 在整个块都到齐后才更新。
func (c *chunkCtx) parseHeader(f byte, b []byte) (chunkHeader, int, bool) {
	size := [4]int{11, 7, 3, 0}[f]
	if len(b) < size {
		return chunkHeader{}, 0, false
	}
	h := chunkHeader{f: f, length: c.length, typ: c.typ, stream: c.stream, ext: c.ext}
	if f < 3 {
		h.ts = uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2])
		h.ext = h.ts == extTimestampMarker
	}
	if f < 2 {
		h.length = int(uint32(b[3])<<16 | uint32(b[4])<<8 | uint32(b[5]))
		h.typ = b[6]
	}
	if f == 0 {
		h.stream = binary.LittleEndian.Uint32(b[7:11])
	}
	n := size
	if h.ext {
		if len(b) < n+4 {
			return chunkHeader{}, 0, false
		}
		h.ts = binary.BigEndian.Uint32(b[n:])
		n += 4
	}
	return h, n, true
}

// commit 把解析出的块头写进上下文：fmt0 的时间戳是绝对值，fmt1、fmt2 是增量，
// fmt3 开始新消息时沿用上一次的增量，续接同一条消息时时间戳不变。
func (c *chunkCtx) commit(h chunkHeader) {
	continuing := h.f == 3 && c.started
	c.length, c.typ, c.stream, c.ext = h.length, h.typ, h.stream, h.ext
	switch h.f {
	case 0:
		c.ts, c.delta = h.ts, 0
	case 1, 2:
		c.delta = h.ts
		c.ts += h.ts
	case 3:
		if !continuing {
			c.ts += c.delta
		}
	}
	c.started = true
}

// NewMessageDecoder 为独立的测试对端保留分块状态，让它也能检查客户端发来的命令。
func NewMessageDecoder() func([]byte) []Message {
	return newChunkReader().Feed
}
