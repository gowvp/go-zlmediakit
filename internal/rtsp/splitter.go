package rtsp

import (
	"bytes"
	"errors"
	"slices"
)

// 分帧用到的固定值。
const (
	// maxCacheSize 是已缓存但还没处理的数据上限：超过就报错断开连接（官方 4MB）。
	maxCacheSize = 4 * 1024 * 1024
	// maxUnframedSize 是找不到请求头结束标记时最多缓存的字节数：超过且没有 "$" 就丢掉全部缓存（官方 256KB）。
	maxUnframedSize = 256 * 1024
	// interleavedHeaderLen 是交织帧头长度："$"、通道号、2 字节长度。
	interleavedHeaderLen = 4
	// emptyHeadLen 是只有 "\r\n\r\n" 的空请求头的长度，这种头被直接忽略。
	emptyHeadLen = 4
)

// ErrCacheOverflow 表示待处理的缓存超过 maxCacheSize，官方版会断开连接。
var ErrCacheOverflow = errors.New("rtsp: 待处理数据过多")

// PacketKind 区分分出来的包是 RTSP 请求还是交织的 RTP/RTCP 帧。
type PacketKind int

const (
	// PacketRequest 是一个完整的 RTSP 请求（含正文）。
	PacketRequest PacketKind = iota
	// PacketInterleaved 是一个 "$" 开头的交织帧。
	PacketInterleaved
)

// Packet 是分帧的结果。
type Packet struct {
	Kind PacketKind
	// Request 在 Kind 为 PacketRequest 时有值。变长正文模式下，第一个数据块之后的数据块
	// 会得到一个空请求（方法为空）。
	Request *Request
	// Frame 在 Kind 为 PacketInterleaved 时有值，包含 4 字节帧头（Frame[1] 是通道号）。
	Frame []byte
}

// Splitter 把 TCP 字节流切成 RTSP 请求和交织帧。零值可用，每个连接一个，不是并发安全的。
type Splitter struct {
	buf        []byte
	interleave bool
	tunnel     bool
	// contentLen 是正在等待的正文长度：0 表示在找请求头，大于 0 是定长正文，小于 0 表示
	// "之后收到的数据全部是正文"（Content-Length 为负数时官方版这样处理，并且不会恢复）。
	contentLen int
	pending    *Request
	isFrame    bool
}

// EnableInterleaved 设置是否识别 "$" 交织帧。官方版在 TCP 方式的 SETUP 成功后打开；
// 没打开时 "$" 开头的数据按普通文本处理。
func (s *Splitter) EnableInterleaved(on bool) {
	s.interleave = on
}

// CanReadInterleaved 表示当前位于完整包边界，允许原生TCP直接读取交织帧。
func (s *Splitter) CanReadInterleaved() bool {
	return s.interleave && !s.tunnel && len(s.buf) == 0 && s.contentLen == 0
}

// EnableTunnel 让服务端的第一条 POST 只取当前粘包的正文，后续交给隧道连续解码。
func (s *Splitter) EnableTunnel() {
	s.tunnel = true
}

// Feed 输入新收到的数据，返回切出的完整包。返回错误表示连接应当断开，错误之前已经切出的包
// 随错误一起返回，调用方应先处理它们。
func (s *Splitter) Feed(data []byte) ([]Packet, error) {
	return s.feed(data, false)
}

// FeedBorrowed 在同步消费的读循环中借用交织帧，调用者须在下一次读取或调用 Feed 前处理完。
// 不完整的尾包仍复制到分帧器自己的缓冲；请求正文始终独立持有。
func (s *Splitter) FeedBorrowed(data []byte) ([]Packet, error) {
	// 握手和隧道首包继续沿用拥有数据的接口。
	return s.feed(data, s.interleave)
}

// feed 只在显式借用模式下跳过完整包复制，保留其他分帧规则。
func (s *Splitter) feed(data []byte, borrow bool) ([]Packet, error) {
	if len(s.buf) > maxCacheSize {
		s.reset()
		return nil, ErrCacheOverflow
	}
	if borrow && len(s.buf) == 0 {
		s.buf = data
	} else {
		s.buf = append(s.buf, data...)
	}
	var out []Packet
	for {
		if err := s.drainHeads(&out, borrow); err != nil {
			return out, err
		}
		if !s.drainBody(&out) {
			if borrow && len(s.buf) > 0 {
				s.buf = slices.Clone(s.buf)
			}
			return out, nil
		}
	}
}

// reset 丢掉全部缓存和状态。
func (s *Splitter) reset() {
	s.buf = nil
	s.contentLen = 0
	s.pending = nil
}

// drainHeads 不断从缓存开头取请求头或交织帧，直到数据不够、需要等正文或缓存用完。
func (s *Splitter) drainHeads(out *[]Packet, borrow bool) error {
	for s.contentLen == 0 && len(s.buf) > 0 {
		end, found := s.searchTail()
		if !found || end == 0 {
			return nil
		}
		head := s.buf[:end]
		s.buf = s.buf[end:]
		n, err := s.onHead(head, out, borrow)
		if err != nil {
			return err
		}
		s.contentLen = n
	}
	return nil
}

// drainBody 处理正文：定长正文收齐就交出一个请求并返回 true（后面可能还有数据要继续切）；
// 变长正文把缓存里的全部数据当作正文；其余情况返回 false，表示本次输入处理完了。
func (s *Splitter) drainBody(out *[]Packet) bool {
	switch {
	case len(s.buf) == 0:
		s.buf = nil
		return false
	case s.contentLen > 0 && len(s.buf) >= s.contentLen:
		s.onBody(s.buf[:s.contentLen], out)
		s.buf = s.buf[s.contentLen:]
		s.contentLen = 0
		return len(s.buf) > 0
	case s.contentLen < 0:
		s.onBody(s.buf, out)
		s.buf = nil
	}
	return false
}

// searchTail 返回缓存开头第一个包的结束位置。交织帧模式下 "$" 开头的数据按帧长度切，
// 其余按 "\r\n\r\n" 找请求头结尾（只在第一个 NUL 之前找）。找不到且缓存超过 maxUnframedSize 时，
// 有 "$" 就从第一个 "$" 之前切出一段（当作垃圾头），没有 "$" 就丢掉全部缓存，连接保持不断。
func (s *Splitter) searchTail() (end int, found bool) {
	if end, found = s.searchPacketTail(); found {
		return end, true
	}
	if len(s.buf) <= maxUnframedSize {
		return 0, false
	}
	if i := bytes.IndexByte(s.buf, '$'); i >= 0 {
		return i, true
	}
	s.reset()
	return 0, false
}

// searchPacketTail 按当前模式找第一个完整包的结束位置，同时记下它是不是交织帧。
func (s *Splitter) searchPacketTail() (end int, found bool) {
	if !s.interleave || s.buf[0] != '$' {
		s.isFrame = false
		return headEnd(s.buf)
	}
	if len(s.buf) < interleavedHeaderLen {
		return 0, false
	}
	n := interleavedHeaderLen + int(s.buf[2])<<8 + int(s.buf[3])
	if len(s.buf) < n {
		return 0, false
	}
	s.isFrame = true
	return n, true
}

// onHead 处理切出的一段数据：交织帧原样交出；空请求头忽略；其余按请求头解析。
// 解析失败时：还没收到交织帧（握手阶段）返回错误断开连接；已经能收交织帧时只丢掉这一段
// （因为服务端发送缓存溢出时，信令可能和 RTP 混在一起）。返回值是后面要等的正文长度。
func (s *Splitter) onHead(head []byte, out *[]Packet, borrow bool) (contentLen int, err error) {
	if s.isFrame {
		if !borrow {
			head = slices.Clone(head)
		}
		*out = append(*out, Packet{Kind: PacketInterleaved, Frame: head})
		return 0, nil
	}
	if len(head) == emptyHeadLen && string(head) == "\r\n\r\n" {
		return 0, nil
	}
	req, err := parseRequestHead(head)
	if err != nil {
		if s.interleave {
			return 0, nil
		}
		return 0, err
	}
	n := req.contentLength()
	if s.tunnel {
		s.tunnel = false
		if req.Method == "POST" {
			n = len(s.buf)
		}
	}
	if n == 0 {
		*out = append(*out, Packet{Kind: PacketRequest, Request: req})
		return 0, nil
	}
	s.pending = req
	return n, nil
}

// contentLength 读 Content-Length，规则同 atoi：读不出得 0，超出 32 位按 32 位截断，可以为负。
func (r *Request) contentLength() int {
	return atoi(r.Header("Content-Length"))
}

// onBody 把正文挂到等待它的请求上交出；没有等待中的请求时（变长正文模式的后续数据块）交出一个空请求。
func (s *Splitter) onBody(body []byte, out *[]Packet) {
	req := s.pending
	if req == nil {
		req = &Request{}
	}
	s.pending = nil
	req.Body = slices.Clone(body)
	*out = append(*out, Packet{Kind: PacketRequest, Request: req})
}
