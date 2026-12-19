// Package shellwire 是对照测试用的原始 Shell 调试服务客户端：直接收发字节，不做 telnet 协商、不补换行，
// 用来给官方版和 Go 版发正常的、畸形的、粘包半包的输入，记录它们回了什么、连接有没有被服务端关闭。
package shellwire

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	// dialTimeout 是建立连接的最长时间。
	dialTimeout = 5 * time.Second
	// maxObserved 是一次观察最多读多少字节：对端乱发数据时不让测试无限读下去。
	maxObserved = 1 << 20
	// readChunk 是每次从连接里读的字节数。
	readChunk = 4096
)

// ErrOverflow 表示一次观察读到的数据超过 maxObserved。
var ErrOverflow = errors.New("shellwire: 一次观察读到的数据太多")

// Session 是一条到 Shell 调试服务的 TCP 连接。
type Session struct {
	conn net.Conn
}

// Dial 连接到 addr（形如 127.0.0.1:9000）。
func Dial(addr string) (*Session, error) {
	conn, err := net.DialTimeout("tcp", addr, dialTimeout)
	if err != nil {
		return nil, err
	}
	return &Session{conn: conn}, nil
}

// Close 关闭连接。
func (s *Session) Close() error { return s.conn.Close() }

// Reset 用 RST 方式强行断开连接：关闭前把 SO_LINGER 设成 0，对端读到的是「连接被重置」而不是正常结束。
// 连接不是 TCP（比如测试里的 net.Pipe）时不支持，返回 errors.ErrUnsupported。
func (s *Session) Reset() error {
	tc, ok := s.conn.(*net.TCPConn)
	if !ok {
		return errors.ErrUnsupported
	}
	if err := tc.SetLinger(0); err != nil {
		return errors.Join(err, tc.Close())
	}
	return tc.Close()
}

// Write 原样写出 b，不补任何字节。
func (s *Session) Write(b []byte) error {
	_, err := s.conn.Write(b)
	return err
}

// isClosedErr 判断读错误是不是「对端把连接关了」：正常关闭（EOF）和被重置（RST）在观察里都算关闭。
func isClosedErr(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || isReset(err)
}

// isReset 判断是不是连接被对端重置。不同系统的错误文字不一样，所以按文字里的关键词判断。
func isReset(err error) bool {
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "connection reset") || strings.Contains(text, "broken pipe") ||
		strings.Contains(text, "forcibly closed")
}

// isTimeout 判断读错误是不是读超时。
func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// readOnce 在 deadline 之前读一次，返回读到的字节和错误。
func (s *Session) readOnce(deadline time.Time) ([]byte, error) {
	if err := s.conn.SetReadDeadline(deadline); err != nil {
		return nil, err
	}
	buf := make([]byte, readChunk)
	n, err := s.conn.Read(buf)
	return buf[:n], err
}

// ReadUntil 一直读，直到收到的内容以 suffix 结尾；返回到这时为止收到的全部内容。
// 连接被关闭或 timeout 到了还没等到 suffix 就返回错误，已经收到的内容照样返回，方便排查。
func (s *Session) ReadUntil(suffix string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	var got []byte
	for !strings.HasSuffix(string(got), suffix) {
		chunk, err := s.readOnce(deadline)
		got = append(got, chunk...)
		if len(got) > maxObserved {
			return string(got), ErrOverflow
		}
		if err != nil {
			return string(got), fmt.Errorf("等待以 %s 结尾的内容: %w（已收到 %s）", strconv.Quote(suffix), err, strconv.Quote(string(got)))
		}
	}
	return string(got), nil
}

// ReadWindow 读 window 这么长时间内到达的全部内容，用来确认「不该有回应」，也可以收尾读取残留。
// 对端在窗口内关闭了连接就提前结束，closed 为真。
func (s *Session) ReadWindow(window time.Duration) (data string, closed bool, err error) {
	// 整个窗口共用一次截止时间。对端关闭后，net.Pipe 再设截止时间会报错，直接读才能拿到 EOF。
	err = s.conn.SetReadDeadline(time.Now().Add(window))
	buf := make([]byte, readChunk)
	var got []byte
	for err == nil {
		var n int
		n, err = s.conn.Read(buf)
		got = append(got, buf[:n]...)
		if len(got) > maxObserved {
			return string(got), false, ErrOverflow
		}
	}
	switch {
	case isTimeout(err):
		return string(got), false, nil
	case isClosedErr(err):
		return string(got), true, nil
	default:
		return string(got), false, err
	}
}

// ReadToClose 一直读到对端关闭连接，返回关闭之前收到的全部内容；timeout 到了连接还没关就返回错误。
func (s *Session) ReadToClose(timeout time.Duration) (string, error) {
	data, closed, err := s.ReadWindow(timeout)
	if err != nil {
		return data, err
	}
	if !closed {
		return data, fmt.Errorf("shellwire: %v 内连接没有被服务端关闭（已收到 %s）", timeout, strconv.Quote(data))
	}
	return data, nil
}
