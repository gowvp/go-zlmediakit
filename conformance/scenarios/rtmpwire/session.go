package rtmpwire

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"net"
	"time"
)

const (
	// DefaultQuiet 是 Drain 默认的“没有新数据就算收完”的静默时长：本机回环上服务端的回复是即时的，
	// 这个值留出 Docker 端口转发和调度的抖动余量。
	DefaultQuiet = 400 * time.Millisecond

	// DefaultMaxWait 是 Drain 默认的最长等待时间。
	DefaultMaxWait = 8 * time.Second

	// tailQuiet 是 StopAfter 条件满足之后再多等的静默时长，用来收完紧跟着的消息和断开动作。
	tailQuiet = 250 * time.Millisecond

	// handshakeTimeout 是等服务端回 S0S1S2 的最长时间。
	handshakeTimeout = 5 * time.Second

	// dialTimeout 是建立 TCP 连接的最长时间。
	dialTimeout = 5 * time.Second

	// writeTimeout 是单次写入的最长时间。
	writeTimeout = 10 * time.Second

	// maxPayloadHexBytes 是金样里最多展示的媒体数据前缀字节数。
	maxPayloadHexBytes = 16
)

// Session 是测试里扮演 RTMP 客户端的一条连接：拼字节发出去，把服务端回来的字节还原成消息，
// 并按“阶段”整理成可以直接写进金样的文档。
type Session struct {
	conn      net.Conn
	rd        *chunkReader
	chunkSize int
	hsDone    bool
	closed    bool
	hs        *HandshakeInfo
	phases    []map[string]any
	err       error
	writeErr  error
	s1        []byte

	// statuses 是收到过的 onStatus 的状态码集合，轮询类用例靠它判断服务端的回应。
	statuses map[string]bool
}

// Dial 连接到 addr（host:port），超时 dialTimeout。
func Dial(addr string) (*Session, error) {
	c, err := net.DialTimeout("tcp", addr, dialTimeout)
	if err != nil {
		return nil, err
	}
	return &Session{conn: c, rd: newChunkReader(), chunkSize: DefaultChunkSize}, nil
}

// DialTLS 连接到 addr（host:port）并完成 TLS 握手，用来测 RTMPS 端口；cfg 为 nil 时用默认配置。
// 测试里服务端用的是自签名证书，调用方在 cfg 里关掉证书校验。
func DialTLS(addr string, cfg *tls.Config) (*Session, error) {
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: dialTimeout}, "tcp", addr, cfg)
	if err != nil {
		return nil, err
	}
	return &Session{conn: c, rd: newChunkReader(), chunkSize: DefaultChunkSize}, nil
}

// Close 关闭连接；重复调用安全。
func (s *Session) Close() {
	_ = s.conn.Close() // 尽力清理：测试连接，关闭失败不影响结论
}

// Err 返回第一个出错的操作的错误；出过错之后后面的操作都不再执行，用例结束时由调用方检查。
func (s *Session) Err() error { return s.err }

// fail 记下第一个错误。
func (s *Session) fail(err error) {
	if s.err == nil && err != nil {
		s.err = err
	}
}

// Write 把原始字节发给服务端；服务端已经断开（上一次 Drain 看到了关闭）时什么都不做，
// 因为这时写入能不能成功取决于 TCP 时序，不应该影响金样。
// 写入过程中服务端断开（比如发超大的消息体，服务端读到一半就关了）也会让写入失败，这同样取决于时序：
// 写入错误先记下来，由下一次 Drain 判断——如果 Drain 看到了服务端断开，这个错误就是预期内的，丢弃；
// 否则说明是真的写不出去，才让用例失败。
func (s *Session) Write(b []byte) {
	if s.closed || s.err != nil {
		return
	}
	if err := s.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		s.fail(err)
		return
	}
	if _, err := s.conn.Write(b); err != nil {
		s.writeErr = err
	}
}

// Send 把一条消息按当前块大小切块，用块流 ID csid 发出。
func (s *Session) Send(m Msg, csid uint32) {
	s.Write(Chunks(m, csid, s.chunkSize))
}

// SendCmd 在块流 3、消息流 stream 上发一条 AMF0 命令（payload 是已编码好的 AMF 字节）。
func (s *Session) SendCmd(stream uint32, payload []byte) {
	s.Send(Msg{Type: TypeCmd, Stream: stream, Payload: payload}, 3)
}

// SetChunkSize 发 Set Chunk Size 消息，随后自己发出的消息改用新的块大小；n 为 0 时自己按 1 字节一块切
// （服务端把 0 当块大小处理，需要精确控制字节的用例改用 Write），超过 1 MiB 时自己最多按 1 MiB 一块切。
func (s *Session) SetChunkSize(n uint32) {
	s.Send(Msg{Type: TypeSetChunkSize, Payload: be32(n)}, 2)
	s.chunkSize = int(min(max(n, 1), maxSendChunkSize))
}

// maxSendChunkSize 是自己发送时采用的块大小上限：服务端声明再大的块，自己也最多按 1 MiB 一块发。
const maxSendChunkSize = 1 << 20

// UserControl 发一条用户控制消息：事件类型 2 字节加事件数据。
func (s *Session) UserControl(event uint16, data []byte) {
	p := append([]byte{byte(event >> 8), byte(event)}, data...)
	s.Send(Msg{Type: TypeUserControl, Payload: p}, 2)
}

// Handshake 发 C0+c1，等服务端的 S0S1S2 并检查，再发回 C2（回显 S1）。
// 服务端在握手阶段就断开时记录阶段 handshake_aborted，由调用方在 Drain 里继续观察。
func (s *Session) Handshake(c1 []byte) {
	s.Write(append([]byte{3}, c1...))
	s.ReadHandshake(c1)
	s.SendC2()
}

// ReadHandshake 等服务端的 S0S1S2（c1 是已经发出的 C1）并检查，记进会话；不发 C2。
func (s *Session) ReadHandshake(c1 []byte) {
	if s.closed || s.err != nil {
		return
	}
	resp, err := s.readFull(1 + 2*HandshakeSize)
	s.fail(err)
	if resp == nil || s.err != nil {
		return
	}
	info := InspectHandshake(resp, c1)
	s.hs, s.s1 = &info, resp[1:1+HandshakeSize]
}

// SkipC2 不发 C2，直接认为握手已经完成：用在 C2 已经由用例自己用别的方式发出（分段、与命令合并等）的场景。
func (s *Session) SkipC2() {
	if s.s1 != nil {
		s.hsDone = true
	}
}

// SendC2 发 C2（回显 S1）并认为握手完成；没有收到过 S1 时什么都不做。
func (s *Session) SendC2() {
	if s.s1 == nil {
		return
	}
	s.Write(s.s1)
	s.hsDone = true
}

// readFull 读满 n 个字节；服务端提前断开返回 nil（并标记 closed），读超时返回错误。
func (s *Session) readFull(n int) ([]byte, error) {
	buf := make([]byte, 0, n)
	tmp := make([]byte, n)
	deadline := time.Now().Add(handshakeTimeout)
	for len(buf) < n {
		if err := s.conn.SetReadDeadline(deadline); err != nil {
			return nil, err
		}
		k, err := s.conn.Read(tmp[:n-len(buf)])
		buf = append(buf, tmp[:k]...)
		if err != nil {
			if isTimeout(err) {
				return nil, fmt.Errorf("等握手回复超时（已收 %d/%d 字节）", len(buf), n)
			}
			s.closed = true
			s.phases = append(s.phases, map[string]any{"name": "handshake_aborted", "received": len(buf), "closed": true})
			return nil, nil
		}
	}
	return buf, nil
}

// isTimeout 判断读写错误是不是超时。
func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// DrainOpt 调整 Drain 的行为。
type DrainOpt func(*drainCfg)

// drainCfg 是 Drain 的参数。
type drainCfg struct {
	quiet       time.Duration
	max         time.Duration
	untilClosed bool
	stopAfter   func(Message) bool
	summary     bool
}

// Quiet 指定静默多久算收完。
func Quiet(d time.Duration) DrainOpt { return func(c *drainCfg) { c.quiet = d } }

// MaxWait 指定最长等待时间。
func MaxWait(d time.Duration) DrainOpt { return func(c *drainCfg) { c.max = d } }

// UntilClosed 一直等到服务端断开（或达到最长等待时间）：用在“服务端会在一段时间后主动断开”的场景。
func UntilClosed() DrainOpt { return func(c *drainCfg) { c.untilClosed = true } }

// StopAfter 在收到满足条件的消息之后只再等一小会儿就结束：用在“服务端要等一阵才回复”的场景。
func StopAfter(pred func(Message) bool) DrainOpt { return func(c *drainCfg) { c.stopAfter = pred } }

// Summary 让这个阶段只记录各类消息的个数，以及协议控制消息（块大小、确认、窗口、带宽、用户控制）的完整内容：
// 用在服务端会回复上千条同样消息的场景，免得金样过大。
func Summary() DrainOpt { return func(c *drainCfg) { c.summary = true } }

// Drain 读服务端发来的数据直到静默（或断开、或达到最长等待），把这一段记成名为 name 的阶段。
func (s *Session) Drain(name string, opts ...DrainOpt) {
	if s.err != nil {
		return
	}
	cfg := newDrainCfg(opts)
	ph := newPhase(name)
	if cfg.summary {
		ph.counts = map[string]int{}
	}
	deadline := time.Now().Add(cfg.max)
	quiet := cfg.quiet
	buf := make([]byte, 64<<10)
	for !s.closed {
		wait := min(quiet, time.Until(deadline))
		if cfg.untilClosed {
			wait = time.Until(deadline)
		}
		if wait <= 0 {
			break
		}
		if err := s.conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
			break
		}
		n, err := s.conn.Read(buf)
		if n > 0 && s.ingest(ph, buf[:n], cfg.stopAfter) {
			quiet, cfg.untilClosed = tailQuiet, false
		}
		if err != nil {
			if !isTimeout(err) {
				s.closed = true
			}
			break
		}
	}
	s.endPhase(ph)
}

// newDrainCfg 把调用方给的选项应用到默认值上。
func newDrainCfg(opts []DrainOpt) drainCfg {
	cfg := drainCfg{quiet: DefaultQuiet, max: DefaultMaxWait}
	for _, o := range opts {
		o(&cfg)
	}
	return cfg
}

// endPhase 收尾一个阶段：把它记进会话；之前 Write 记下的写入错误，只有在服务端没有断开时才算用例失败
// （服务端先断开、客户端后写入失败是预期内的）。
func (s *Session) endPhase(ph *phase) {
	ph.finish(s.closed, s.rd.Pending())
	s.phases = append(s.phases, ph.doc)
	if s.writeErr != nil && !s.closed {
		s.fail(s.writeErr)
	}
	s.writeErr = nil
}

// ingest 处理一次读到的字节：握手完成之前只记长度，完成之后还原成消息；返回是否出现了满足 stop 条件的消息。
func (s *Session) ingest(ph *phase, data []byte, stop func(Message) bool) bool {
	ph.wireLen += len(data)
	ph.wire.Write(data)
	if !s.hsDone {
		return false
	}
	hit := false
	for _, m := range s.rd.Feed(data) {
		if code := statusCode(m); code != "" {
			if s.statuses == nil {
				s.statuses = map[string]bool{}
			}
			s.statuses[code] = true
		}
		ph.add(m)
		if stop != nil && stop(m) {
			hit = true
		}
	}
	return hit
}

// phase 是正在记录的一个阶段。
type phase struct {
	name     string
	messages []any
	counts   map[string]int
	wireLen  int
	wire     hash.Hash
	doc      map[string]any
}

// add 记录一条消息：摘要模式只数个数（协议控制消息仍完整记录），否则整条记录。
func (p *phase) add(m Message) {
	if p.counts == nil {
		p.messages = append(p.messages, describe(m))
		return
	}
	if m.Type >= TypeSetChunkSize && m.Type <= TypePeerBW {
		p.messages = append(p.messages, describe(m))
		return
	}
	p.counts[summaryKey(m)]++
}

// summaryKey 返回摘要模式下一条消息归属的类别名：命令按命令名分，其他按类型号分。
func summaryKey(m Message) string {
	if m.Type == TypeCmd || m.Type == TypeData {
		if v := Decode(m.Payload); len(v) > 0 {
			if name, ok := v[0].(string); ok {
				return fmt.Sprintf("type%d:%s", m.Type, name)
			}
		}
	}
	return fmt.Sprintf("type%d", m.Type)
}

// newPhase 创建一个空阶段。
func newPhase(name string) *phase {
	return &phase{name: name, messages: []any{}, wire: sha256.New()}
}

// finish 把阶段整理成金样里的文档。
func (p *phase) finish(closed bool, pending int) {
	p.doc = map[string]any{"name": p.name, "messages": p.messages, "closed": closed, "wire_bytes": p.wireLen}
	if p.wireLen > 0 {
		p.doc["wire_sha256"] = hex.EncodeToString(p.wire.Sum(nil))
	}
	if pending > 0 {
		p.doc["partial_bytes"] = pending
	}
	if p.counts != nil {
		p.doc["counts"] = p.counts
	}
}

// Result 返回整个会话的文档：握手检查结果（如果做过）、各阶段和最终是否被断开。
func (s *Session) Result() map[string]any {
	out := map[string]any{"phases": s.phases, "closed": s.closed}
	if s.hs != nil {
		out["handshake"] = s.hs
	}
	return out
}

// describe 把一条服务端消息整理成金样里的一项：头部字段加按类型解出的内容。
func describe(m Message) map[string]any {
	d := map[string]any{"csid": m.CSID, "type": m.Type, "stream": m.Stream, "ts": m.TS, "len": len(m.Payload)}
	switch m.Type {
	case TypeSetChunkSize, TypeAck, TypeWinAckSize, TypeAbort:
		d["value"] = beUint(m.Payload, 0, 4)
	case TypePeerBW:
		d["value"], d["limit_type"] = beUint(m.Payload, 0, 4), beUint(m.Payload, 4, 1)
	case TypeUserControl:
		d["event"], d["data_hex"] = beUint(m.Payload, 0, 2), hexTail(m.Payload, 2)
	case TypeCmd, TypeData:
		d["amf"] = Decode(m.Payload)
	case TypeAudio, TypeVideo:
		d["head_hex"] = hex.EncodeToString(m.Payload[:min(len(m.Payload), maxPayloadHexBytes)])
		d["sha256"] = fmt.Sprintf("%x", sha256.Sum256(m.Payload))
	default:
		d["hex"] = hex.EncodeToString(m.Payload)
	}
	return d
}

// beUint 从 b 的 off 位置读 n 字节大端整数；数据不够时返回 -1，让金样里能看出消息过短。
func beUint(b []byte, off, n int) int64 {
	if len(b) < off+n {
		return -1
	}
	var v uint64
	for _, c := range b[off : off+n] {
		v = v<<8 | uint64(c)
	}
	return int64(v)
}

// hexTail 返回 b 从 off 起的十六进制文本。
func hexTail(b []byte, off int) string {
	if len(b) <= off {
		return ""
	}
	return hex.EncodeToString(b[off:])
}

// Env 是一次 Doc 里的连接工厂：能同时开多条连接，结束时统一关闭。
type Env struct {
	Addr     string
	sessions []*Session
}

// Dial 新开一条到被测服务的连接。
func (e *Env) Dial() (*Session, error) {
	s, err := Dial(e.Addr)
	if err != nil {
		return nil, err
	}
	e.sessions = append(e.sessions, s)
	return s, nil
}

// Close 关闭所有连接。
func (e *Env) Close() {
	for _, s := range e.sessions {
		s.Close()
	}
}
