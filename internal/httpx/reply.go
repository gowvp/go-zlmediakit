package httpx

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"time"
)

const (
	// dateLayout 是 Date 头的格式，对应官方版 strftime 的 "%a, %b %d %Y %H:%M:%S GMT"：
	// 月份写在日前面、年份在后面，和标准的 RFC 1123 不同，必须照官方版来。
	dateLayout = "Mon, Jan 02 2006 15:04:05 GMT"

	// keepAliveMax 是 Keep-Alive 头里的 max 值；官方版固定写 100，也从不按它去限制请求数。
	keepAliveMax = 100

	// defaultContentType 是有响应体却没指定类型时用的类型。
	defaultContentType = "text/plain"

	// writeTimeout 是直接写响应时给连接的写超时。
	writeTimeout = 10 * time.Second

	// lingerTimeout 和 lingerMaxBytes 限制回完响应、断开连接前读掉对端剩余数据所花的时间和字节数：
	// 不读就关会让对端收到连接重置、读不到刚发出的响应。
	lingerTimeout  = time.Second
	lingerMaxBytes = 1 << 20
)

// Header 是一个响应头。名字的大小写按调用方写的原样输出（比如 Sec-WebSocket-Accept）。
type Header struct {
	Name  string
	Value string
}

// Reply 描述一次响应，由 Server.Respond 补齐公共的头并发出。
type Reply struct {
	Status int

	// Headers 是调用方指定的头；和核心补的默认头同名（不区分大小写）时以调用方的为准。
	Headers []Header

	// ContentType 不含 charset；有响应体而这里为空时用 text/plain。没有响应体时不输出 Content-Type。
	ContentType string

	Body []byte

	// BodyReader 非空时用它当响应体（Body 被忽略），长度固定为 BodySize；用于大文件，避免整个读进内存。
	// Respond 发完（或发送失败）后会关闭它。
	BodyReader io.ReadCloser

	// BodySize 是 BodyReader 里要发送的字节数。
	BodySize int64

	// OnBodyWritten observes successfully written response-body bytes, excluding HTTP headers.
	// Long streams report each write; finite responses report the completed copy (including partial failures).
	OnBodyWritten func(int)
	OnBodyDone    func()

	// Close 为真表示回完就断开连接，Connection 头写 close（调用方的 Headers 里另有 Connection 时以它为准）。
	Close bool

	// Shutdown 为真表示回完就断开连接，但响应头照常写 Connection: keep-alive：
	// 官方版 API 在业务异常（鉴权失败、参数错误等）后会异步关闭会话，响应里却没有 close 的声明。
	Shutdown bool

	// NoContentLength 为真时不写 Content-Length，响应用于 HTTP-FLV 等长连接直播；此时 BodyReader 会一直读到 EOF。
	NoContentLength bool
}

// headerSet 是按“先到先得”规则累积的响应头，名字不区分大小写，对应官方版 StrCaseMap 的 emplace。
type headerSet []Header

// emplace 名字还没有时才追加。
func (hs *headerSet) emplace(name, value string) {
	if !hs.has(name) {
		*hs = append(*hs, Header{name, value})
	}
}

// set 名字已有时覆盖它的值，没有就追加。
func (hs *headerSet) set(name, value string) {
	for i := range *hs {
		if equalFoldASCII((*hs)[i].Name, name) {
			(*hs)[i].Value = value
			return
		}
	}
	*hs = append(*hs, Header{name, value})
}

// has 判断名字是否已经存在。
func (hs headerSet) has(name string) bool {
	return slices.ContainsFunc(hs, func(h Header) bool { return equalFoldASCII(h.Name, name) })
}

// sorted 返回按名字排序（不区分大小写）的副本，输出顺序和官方版一致。
func (hs headerSet) sorted() headerSet {
	out := slices.Clone(hs)
	slices.SortStableFunc(out, func(a, b Header) int { return compareFoldASCII(a.Name, b.Name) })
	return out
}

// DateString 把时间写成官方版 Date 头的格式，比如 Fri, Dec 18 2026 04:58:16 GMT。
func DateString(t time.Time) string { return t.UTC().Format(dateLayout) }

// size 返回响应体的字节数。
func (rep Reply) size() int64 {
	if rep.BodyReader != nil {
		return rep.BodySize
	}
	return int64(len(rep.Body))
}

// buildHeaders 按官方版 HttpSession::sendResponse 的规则补齐公共头：Date、Server、Connection、
// 允许跨域时的三个头、Keep-Alive、Content-Length、Content-Type。调用方已经给的头不会被覆盖，Content-Length 例外：它总是等于响应体长度。
func (s *Server) buildHeaders(r *http.Request, rep Reply) headerSet {
	snap := s.cfg.Snapshot()
	hs := headerSet(slices.Clone(rep.Headers))
	hs.emplace("Date", DateString(time.Now()))
	hs.emplace("Server", s.serverName)
	if rep.Close {
		hs.emplace("Connection", "close")
	} else {
		hs.emplace("Connection", "keep-alive")
	}
	if origin := r.Header.Get("Origin"); origin != "" && s.originAllowed(origin) {
		hs.emplace("Access-Control-Allow-Origin", origin)
		hs.emplace("Access-Control-Allow-Credentials", "true")
		hs.emplace("Vary", "Origin")
	}
	if !rep.Close {
		hs.emplace("Keep-Alive", "timeout="+strconv.Itoa(snap.Int("http.keepAliveSecond"))+", max="+strconv.Itoa(keepAliveMax))
	}
	size := rep.size()
	if !rep.NoContentLength {
		hs.set("Content-Length", strconv.FormatInt(size, 10))
	}
	if rep.Status != http.StatusSwitchingProtocols && (rep.NoContentLength || size > 0) {
		ct := rep.ContentType
		if ct == "" {
			ct = defaultContentType
		}
		hs.emplace("Content-Type", ct+"; charset="+snap.Get("http.charSet"))
	}
	return hs
}

// Respond 发出一次响应，是核心里响应头和响应行的唯一出口。
// 要断开连接的响应（Close、请求要求 close、HTTP/1.0 请求）自己写出完整报文再关连接，
// 这样状态文字、Connection 头都和官方版一致；其余响应交给标准库在长连接上发送。
func (s *Server) Respond(w http.ResponseWriter, r *http.Request, rep Reply) {
	if rep.OnBodyDone != nil {
		defer rep.OnBodyDone()
	}
	if rep.BodyReader != nil {
		defer rep.BodyReader.Close() //nolint:errcheck // 尽力清理：文件已读完或发送失败
	}
	hs := s.buildHeaders(r, rep)
	if rep.NoContentLength && rep.BodyReader != nil {
		if s.streamBody(w, r, rep, hs) {
			return
		}
	}
	if rep.Close || rep.Shutdown || r.Close || (r.ProtoMajor == 1 && r.ProtoMinor == 0) {
		if s.writeAndClose(w, r, rep, hs) {
			return
		}
	}
	h := w.Header()
	for _, kv := range hs {
		h[kv.Name] = append(h[kv.Name], kv.Value)
	}
	w.WriteHeader(rep.Status)
	if r.Method != http.MethodHead {
		// 写失败说明对端已断开，没有补救办法，连接会由标准库关掉。
		if err := rep.writeBody(w, rep.NoContentLength); err != nil {
			s.logWriteError(r, err)
		}
	}
}

// writeBody 把响应体写给 w：有 BodyReader 就流式复制（NoContentLength 时读到 EOF），否则写 Body。
func (rep Reply) writeBody(w io.Writer, unbounded bool) error {
	if rep.BodyReader != nil {
		if unbounded {
			if rep.OnBodyWritten != nil {
				w = bodyCounter{w, rep.OnBodyWritten}
			}
			_, err := io.Copy(w, rep.BodyReader)
			return err
		}
		n, err := io.CopyN(w, rep.BodyReader, rep.BodySize)
		if rep.OnBodyWritten != nil {
			rep.OnBodyWritten(int(n))
		}
		return err
	}
	n, err := w.Write(rep.Body)
	if rep.OnBodyWritten != nil {
		rep.OnBodyWritten(n)
	}
	return err
}

type bodyCounter struct {
	io.Writer
	report func(int)
}

// Write 保留写入结果并累计真实写出的响应字节。
func (w bodyCounter) Write(b []byte) (int, error) {
	n, err := w.Writer.Write(b)
	w.report(n)
	return n, err
}

// streamBody 接管连接写出无 Content-Length 的直播响应，正文读完前保持连接；和官方 http-flv 一样。
func (s *Server) streamBody(w http.ResponseWriter, r *http.Request, rep Reply, hs headerSet) bool {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return false
	}
	conn, _, err := hj.Hijack()
	if err != nil {
		s.logWriteError(r, err)
		return false
	}
	stopFraming(conn)
	var buf bytes.Buffer
	buf.WriteString("HTTP/1.1 " + strconv.Itoa(rep.Status) + " " + StatusMessage(rep.Status) + "\r\n")
	for _, kv := range hs.sorted() {
		buf.WriteString(kv.Name + ": " + kv.Value + "\r\n")
	}
	buf.WriteString("\r\n")
	if _, err := conn.Write(buf.Bytes()); err != nil {
		s.logWriteError(r, err)
		_ = conn.Close() // 尽力清理：头没写完
		return true
	}
	if r.Method != http.MethodHead {
		// 接管后 net/http 不再监听断开。只有直播使用这个长响应，观众离开时关闭管道，让空闲流也能退出。
		go func() {
			if _, err := io.Copy(io.Discard, conn); err != nil {
				s.logWriteError(r, err)
			}
			_ = rep.BodyReader.Close() // 尽力清理：解除直播管道等待
		}()
		if err := rep.writeBody(conn, true); err != nil {
			s.logWriteError(r, err)
		}
	}
	lingerClose(conn, bufio.NewReader(conn))
	return true
}

// writeAndClose 接管连接，写出完整响应后关闭连接；响应写不出去时也关闭。
// 写响应的方式不支持接管连接（比如测试里的记录器）时返回 false，由调用方走普通写法。
func (s *Server) writeAndClose(w http.ResponseWriter, r *http.Request, rep Reply, hs headerSet) bool {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return false
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		s.logWriteError(r, err)
		return false
	}
	stopFraming(conn)
	var buf bytes.Buffer
	buf.WriteString("HTTP/1.1 " + strconv.Itoa(rep.Status) + " " + StatusMessage(rep.Status) + "\r\n")
	for _, kv := range hs.sorted() {
		buf.WriteString(kv.Name + ": " + kv.Value + "\r\n")
	}
	buf.WriteString("\r\n")
	headerBytes := buf.Len()
	if r.Method != http.MethodHead && rep.BodyReader == nil {
		buf.Write(rep.Body)
	}
	if err := conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err == nil {
		n, err := conn.Write(buf.Bytes())
		if rep.OnBodyWritten != nil && r.Method != http.MethodHead && rep.BodyReader == nil {
			rep.OnBodyWritten(max(0, n-headerBytes))
		}
		if err != nil {
			s.logWriteError(r, err)
		} else if r.Method != http.MethodHead && rep.BodyReader != nil {
			if err := rep.writeBody(conn, rep.NoContentLength); err != nil {
				s.logWriteError(r, err)
			}
		}
	}
	lingerClose(conn, rw.Reader)
	return true
}

// lingerClose 先告诉对端不会再写，再把对端剩余的数据读掉一小段，最后关闭连接。
// 明文 TCP 连接先做半关闭，包了一层（比如登记进负载统计的）也一样，所以按有没有 CloseWrite 方法判断而不是按具体类型；
// TLS 连接不做 TCP 半关闭，它关闭时自己会发 close_notify。
func lingerClose(conn net.Conn, br *bufio.Reader) {
	if _, isTLS := conn.(*tls.Conn); !isTLS {
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite() // 尽力清理：对端没收到半关闭只会多等一会儿
		}
	}
	if err := conn.SetReadDeadline(time.Now().Add(lingerTimeout)); err == nil {
		buf := make([]byte, 4096)
		for total := 0; total < lingerMaxBytes; {
			n, err := br.Read(buf)
			total += n
			if err != nil {
				break
			}
		}
	}
	_ = conn.Close() // 尽力清理：连接已经用完
}
