package rtspserver

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/rtsp"
	"github.com/gowvp/go-zlmediakit/internal/version"
)

const (
	// HTTP 握手不使用 RTSP 的版本号，两个方向都要独立确认。
	tunnelResponse = "HTTP/1.0 200 OK\r\nCache-Control: no-store\r\nContent-Type: application/x-rtsp-tunnelled\r\nCSeq: %d\r\nDate: %s\r\nPragma: no-store\r\nServer: %s\r\n\r\n"
	// Base64 每四个字符最多解出三个字节，跨读取只保留不满一组的尾部。
	base64Group = 4
)

// tunnel 只在同一条隧道上串行处理输入，避免 POST 和 GET 的读循环同时改变鉴权或播放状态。
type tunnel struct {
	mu  sync.Mutex
	get *session
}

// serveTunnel 以连接起点计算握手期限。POST 自身没有 RTSP 会话，超时不影响已经开始播放的 GET。
func (s *session) serveTunnel(r *rtsp.Request, buf []byte) {
	timeout := time.Duration(s.srv.cfg.HandshakeSeconds) * time.Second
	if timeout <= 0 {
		timeout = defaultKeepAlive
	}
	if err := s.conn.SetReadDeadline(s.started.Add(timeout)); err != nil {
		return
	}
	key := r.Header("x-sessioncookie")
	ack := []byte(fmt.Sprintf(tunnelResponse, r.CSeq(), time.Now().UTC().Format(dateLayout), version.ServerName()))
	if r.Method == "GET" {
		s.readGet(key, ack, buf)
		return
	}
	value, ok := s.srv.getters.LoadAndDelete(key)
	if !ok {
		return
	}
	if err := s.write(ack); err != nil {
		return
	}
	s.readPost(value.(*tunnel), r.Body, buf)
}

// readGet 先锁住隧道再登记，确保同时到达的 POST 不会抢在 HTTP 确认前写回控制响应。
func (s *session) readGet(key string, ack, buf []byte) {
	t := &tunnel{get: s}
	t.mu.Lock()
	s.srv.getters.Store(key, t)
	defer s.srv.getters.CompareAndDelete(key, t)
	defer t.detach()
	err := s.write(ack)
	t.mu.Unlock()
	if err != nil {
		return
	}
	for {
		n, err := s.conn.Conn.Read(buf)
		if n > 0 && !t.feed(buf[:n]) {
			return
		}
		if err != nil {
			return
		}
	}
}

// detach 等待正在执行的控制命令结束再释放 GET，后续 POST 数据不会进入同名新连接。
func (t *tunnel) detach() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.get = nil
}

// feed 复用 GET 的分帧和鉴权状态。GET 结束后，POST 在下次发送数据时发现对端已经离开。
func (t *tunnel) feed(data []byte) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.get
	if s == nil {
		return false
	}
	s.total.Add(uint64(len(data)))
	pkts, err := s.splitter.Feed(data)
	if e := s.handlePackets(pkts); e != nil || err != nil {
		s.Close()
		t.get = nil
		return true
	}
	if s.id != "" {
		deadline := s.playDeadline()
		if s.publisher {
			deadline = time.Now().Add(s.srv.TCPOptions().IdleTimeout)
		}
		if err := s.conn.SetReadDeadline(deadline); err != nil {
			s.Close()
			return false
		}
	}
	return true
}

// readPost 把握手时粘在头部后的数据和后续 TCP 分片连续解码，内存占用不随声明的正文长度增长。
func (s *session) readPost(t *tunnel, first, buf []byte) {
	// 首次正文来自同一块读缓冲，长度不超过缓冲区。后续直接在尾部续读，保留最多三个字符。
	n := copy(buf, first)
	var readErr error
	for {
		size := n / base64Group * base64Group
		if size > 0 {
			decoded, err := decodeTunnel(buf[:size])
			if err != nil || !t.feed(decoded) {
				return
			}
		}
		if readErr != nil {
			return
		}
		pending := copy(buf, buf[size:n])
		n, readErr = s.conn.Conn.Read(buf[pending:])
		s.total.Add(uint64(n))
		n += pending
	}
}

// decodeTunnel 按填充符拆开同一次读取里的多条独立编码请求，避免把下一条的开头当成非法尾部。耗时 O(n)。
func decodeTunnel(data []byte) ([]byte, error) {
	decoded := make([]byte, 0, base64.StdEncoding.DecodedLen(len(data)))
	for len(data) > 0 {
		end := len(data)
		if i := bytes.IndexByte(data, '='); i >= 0 {
			end = (i/base64Group + 1) * base64Group
		}
		var err error
		decoded, err = base64.StdEncoding.AppendDecode(decoded, data[:end])
		if err != nil {
			return nil, err
		}
		data = data[end:]
	}
	return decoded, nil
}
