package harness

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// maxHTTPHeadBytes 是起始行加全部头域允许的最大字节数，超出就当对方在乱发。
	maxHTTPHeadBytes = 64 << 10

	// maxHTTPBodyBytes 是单个 HTTP 报文体允许的最大字节数，防止测试被超大响应拖垮。
	maxHTTPBodyBytes = 16 << 20

	// defaultHTTPClient 是单次请求读写的默认超时。
	defaultHTTPClient = 10 * time.Second

	// maxChunkLineBytes 是 chunked 的块大小行（含扩展）允许的最大字节数。
	maxChunkLineBytes = 4 << 10

	// maxInterimResponses 是允许连续出现的 1xx 中间响应个数，超出就报错，避免无限循环。
	maxInterimResponses = 16

	// maxLeadingBlankLines 是起始行之前允许跳过的空行个数。
	maxLeadingBlankLines = 8

	// minBlankLineBytes 是头域结束的空行（\r\n）占的字节数，预算不够它就说明头域超限了。
	minBlankLineBytes = 2
)

// errLineTooLong 表示一行超过了调用方给的上限，由各调用方换成带上下文的错误文案。
var errLineTooLong = errors.New("一行过长")

// wireReader 包住带缓冲的连接读取，并统计解析过程中真正消费的字节数，
// 这样超时、超限等错误里写的“已读字节数”才是对方实际发来的量，而不是缓冲区剩余量。
type wireReader struct {
	br *bufio.Reader
	n  int
}

// readLine 读一行并去掉行尾的 \r\n（或单独的 \n）；一行超过 limit 字节就报错，
// 这样不会因为对方不发换行而一直攒内存。
func (w *wireReader) readLine(limit int) (string, error) {
	var line []byte
	for {
		part, err := w.br.ReadSlice('\n')
		w.n += len(part)
		line = append(line, part...)
		if len(line) > limit {
			return "", errLineTooLong
		}
		if err == nil {
			break
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return "", err
	}
	line = bytes.TrimSuffix(line, []byte("\n"))
	line = bytes.TrimSuffix(line, []byte("\r"))
	return string(line), nil
}

// readFull 精确读 n 个字节，读不满就返回已读到的部分和错误。
func (w *wireReader) readFull(n int) ([]byte, error) {
	buf := make([]byte, n)
	read, err := io.ReadFull(w.br, buf)
	w.n += read
	return buf[:read], err
}

// readToEOF 一直读到对端关闭连接；超过 limit 字节报错，读到超时等非 EOF 错误也报错，
// 因为只有对端干净地关闭才说明响应体收齐了。
func (w *wireReader) readToEOF(limit int) ([]byte, error) {
	var buf bytes.Buffer
	n, err := io.Copy(&buf, io.LimitReader(w.br, int64(limit)+1))
	w.n += int(n)
	if err != nil {
		return buf.Bytes(), err
	}
	if buf.Len() > limit {
		return buf.Bytes()[:limit], fmt.Errorf("体超过上限 %d 字节", limit)
	}
	return buf.Bytes(), nil
}

// withCount 给错误补上已读字节数，所有解析失败都走这里，格式统一。
func (w *wireReader) withCount(err error) error {
	return fmt.Errorf("%w（已读 %d 字节）", err, w.n)
}

// readHTTPResponse 从连接读完一条最终响应；第二返回值为 true 表示体是靠连接关闭收齐的，
// 这条连接之后不能再发请求。1xx 中间响应（101 除外）会被读完并丢弃。
func readHTTPResponse(r *bufio.Reader, reqMethod string) (Response, bool, error) {
	w := &wireReader{br: r}
	resp, err := readFinalResponseHead(w)
	if err != nil {
		return resp, false, w.withCount(err)
	}
	if !responseMayHaveBody(reqMethod, resp.Status) {
		return resp, false, nil
	}
	body, chunked, untilEOF, err := readMessageBody(w, resp.Headers, true)
	resp.Body, resp.Chunked = body, chunked
	if err != nil {
		return resp, untilEOF, w.withCount(err)
	}
	return resp, untilEOF, nil
}

// readFinalResponseHead 读到最终响应的状态行和头域，中间的 1xx（100、102、103 等）读完丢弃；
// 101 是协议切换，之后不再有 HTTP 报文，所以当作最终响应。
func readFinalResponseHead(w *wireReader) (Response, error) {
	for range maxInterimResponses + 1 {
		resp, err := readResponseHead(w)
		if err != nil {
			return resp, err
		}
		if resp.Status < 100 || resp.Status >= 200 || resp.Status == 101 {
			return resp, nil
		}
	}
	return Response{}, fmt.Errorf("1xx 中间响应超过 %d 个", maxInterimResponses)
}

// readResponseHead 读一段「状态行 + 头域」，起始行之前允许有少量空行。
func readResponseHead(w *wireReader) (Response, error) {
	var line string
	var err error
	for range maxLeadingBlankLines + 1 {
		line, err = w.readLine(maxHTTPHeadBytes)
		if errors.Is(err, errLineTooLong) {
			return Response{}, fmt.Errorf("状态行超过 %d 字节", maxHTTPHeadBytes)
		}
		if err != nil {
			return Response{}, fmt.Errorf("读状态行: %w", err)
		}
		if line != "" {
			break
		}
	}
	if line == "" {
		return Response{}, fmt.Errorf("状态行之前的空行超过 %d 个", maxLeadingBlankLines)
	}
	resp, err := parseStatusLine(line)
	if err != nil {
		return Response{}, err
	}
	resp.Headers, err = readHeaderBlock(w, maxHTTPHeadBytes-len(line))
	if err != nil {
		return resp, fmt.Errorf("读响应头: %w", err)
	}
	return resp, nil
}

// parseStatusLine 解析「HTTP/x.y 三位状态码 [原因短语]」；原因短语可以缺省或为空。
func parseStatusLine(line string) (Response, error) {
	version, rest, ok := strings.Cut(line, " ")
	if !ok || !strings.HasPrefix(version, "HTTP/") {
		return Response{}, fmt.Errorf("状态行畸形: %q", line)
	}
	code, reason, _ := strings.Cut(rest, " ")
	status, err := parseStatusCode(code)
	if err != nil {
		return Response{}, fmt.Errorf("状态行畸形: %q: %w", line, err)
	}
	return Response{Version: version, Status: status, Reason: reason}, nil
}

// parseStatusCode 要求状态码恰好是 100 到 999 的三位十进制数。
func parseStatusCode(code string) (int, error) {
	if len(code) != 3 {
		return 0, fmt.Errorf("状态码不是三位数字: %q", code)
	}
	n := 0
	for _, c := range []byte(code) {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("状态码不是三位数字: %q", code)
		}
		n = n*10 + int(c-'0')
	}
	if n < 100 {
		return 0, fmt.Errorf("状态码小于 100: %q", code)
	}
	return n, nil
}

// responseMayHaveBody 判断这条响应之后是否还可能有报文体：
// HEAD 的响应、全部 1xx、204、304 都没有体。
func responseMayHaveBody(reqMethod string, status int) bool {
	if reqMethod == "HEAD" {
		return false
	}
	return status >= 200 && status != 204 && status != 304
}

// readHeaderBlock 读头域直到空行。budget 是头域还能用的字节数，用完还没读到空行就报错；
// 以空白开头的续行（obs-fold）并入上一个头，头名必须是合法的 token，不含空白与控制字符。
func readHeaderBlock(w *wireReader, budget int) ([]Header, error) {
	var headers []Header
	for {
		if budget < minBlankLineBytes {
			return nil, fmt.Errorf("起始行和头域超过 %d 字节", maxHTTPHeadBytes)
		}
		before := w.n
		line, err := w.readLine(budget)
		if errors.Is(err, errLineTooLong) {
			return nil, fmt.Errorf("起始行和头域超过 %d 字节", maxHTTPHeadBytes)
		}
		if err != nil {
			return nil, err
		}
		budget -= w.n - before
		if line == "" {
			return headers, nil
		}
		if line[0] == ' ' || line[0] == '\t' {
			if len(headers) == 0 {
				return nil, fmt.Errorf("头续行前面没有头: %q", line)
			}
			last := &headers[len(headers)-1]
			last.Value += " " + strings.Trim(line, " \t")
			continue
		}
		h, err := parseHeaderLine(line)
		if err != nil {
			return nil, err
		}
		headers = append(headers, h)
	}
}

// parseHeaderLine 解析「名: 值」，值两端的空格和制表符去掉，名字原样保留大小写。
func parseHeaderLine(line string) (Header, error) {
	name, value, ok := strings.Cut(line, ":")
	if !ok {
		return Header{}, fmt.Errorf("头行缺少冒号: %q", line)
	}
	if !validHTTPHeaderName(name) {
		return Header{}, fmt.Errorf("头名非法: %q", name)
	}
	return Header{Name: name, Value: strings.Trim(value, " \t")}, nil
}

// validHTTPHeaderName 检查头名是 RFC 7230 的 token：只含字母、数字和 !#$%&'*+-.^_`|~。
func validHTTPHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range []byte(name) {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// parseContentLength 从头域取 Content-Length；只接受纯数字，多个头的值必须一致。
// 返回值依次为长度、是否出现过该头、错误。
func parseContentLength(headers []Header) (int, bool, error) {
	length, found := 0, false
	for _, h := range headers {
		if !strings.EqualFold(h.Name, "Content-Length") {
			continue
		}
		n, err := parseDecimal(h.Value)
		if err != nil {
			return 0, false, fmt.Errorf("Content-Length 非法: %q（%w）", h.Value, err)
		}
		if found && n != length {
			return 0, false, fmt.Errorf("Content-Length 冲突: %d 与 %d", length, n)
		}
		length, found = n, true
	}
	return length, found, nil
}

// parseDecimal 把纯数字字符串转成不超过 maxHTTPBodyBytes 的整数，带符号、空串、
// 前后空白一律报错（strconv 的宽松解析会接受 +5 这类写法）。
func parseDecimal(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("空值")
	}
	n := 0
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("含非数字字符")
		}
		n = n*10 + int(c-'0')
		if n > maxHTTPBodyBytes {
			return 0, fmt.Errorf("超过上限 %d 字节", maxHTTPBodyBytes)
		}
	}
	return n, nil
}

// hasChunkedEncoding 判断 Transfer-Encoding 头是否声明了 chunked。
func hasChunkedEncoding(headers []Header) bool {
	for _, h := range headers {
		if strings.EqualFold(h.Name, "Transfer-Encoding") && strings.Contains(strings.ToLower(h.Value), "chunked") {
			return true
		}
	}
	return false
}

// readMessageBody 按 chunked、Content-Length 的优先级读完报文体。
// untilCloseOK 为 true（响应）时，两者都没有就一直读到连接关闭，返回的 untilEOF 为 true；
// 为 false（请求）时，两者都没有就认为没有体。
func readMessageBody(w *wireReader, headers []Header, untilCloseOK bool) (body []byte, chunked, untilEOF bool, err error) {
	if hasChunkedEncoding(headers) {
		body, err = readChunkedBody(w, maxHTTPBodyBytes)
		if err != nil {
			err = fmt.Errorf("读体: %w", err)
		}
		return body, true, false, err
	}
	length, found, err := parseContentLength(headers)
	if err != nil {
		return nil, false, false, err
	}
	if found {
		body, err = w.readFull(length)
		if err != nil {
			err = fmt.Errorf("读体: %w", err)
		}
		return body, false, false, err
	}
	if !untilCloseOK {
		return nil, false, false, nil
	}
	body, err = w.readToEOF(maxHTTPBodyBytes)
	if err != nil {
		err = fmt.Errorf("读体直到连接关闭: %w", err)
	}
	return body, false, true, err
}

// parseChunkSize 解析 chunked 的块大小行：十六进制数字，分号后的扩展忽略，
// 不接受正负号、空值和超过 maxHTTPBodyBytes 的值。
func parseChunkSize(line string) (int, error) {
	sizeText, _, _ := strings.Cut(line, ";")
	sizeText = strings.Trim(sizeText, " \t")
	if sizeText == "" {
		return 0, fmt.Errorf("块大小为空: %q", line)
	}
	for _, c := range []byte(sizeText) {
		if !isHexDigit(c) {
			return 0, fmt.Errorf("块大小含非十六进制字符: %q", line)
		}
	}
	size, err := strconv.ParseUint(sizeText, 16, 63)
	if err != nil || size > maxHTTPBodyBytes {
		return 0, fmt.Errorf("块大小超过上限 %d 字节: %q", maxHTTPBodyBytes, line)
	}
	return int(size), nil
}

// isHexDigit 判断一个字节是不是十六进制数字。
func isHexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// readChunkedBody 解码 chunked 报文体：每块后面必须跟换行，最后一块（大小 0）之后的
// 尾部头读完丢弃；累计超过 limit 字节报错。
func readChunkedBody(w *wireReader, limit int) ([]byte, error) {
	var out []byte
	for {
		line, err := w.readLine(maxChunkLineBytes)
		if errors.Is(err, errLineTooLong) {
			return out, fmt.Errorf("块大小行超过 %d 字节", maxChunkLineBytes)
		}
		if err != nil {
			return out, fmt.Errorf("读块大小行: %w", err)
		}
		size, err := parseChunkSize(line)
		if err != nil {
			return out, err
		}
		if size == 0 {
			return out, skipTrailers(w)
		}
		if size > limit-len(out) {
			return out, fmt.Errorf("chunked 体超过上限 %d 字节", limit)
		}
		chunk, err := w.readFull(size)
		out = append(out, chunk...)
		if err != nil {
			return out, fmt.Errorf("读块数据: %w", err)
		}
		if err := expectBlankLine(w); err != nil {
			return out, err
		}
	}
}

// expectBlankLine 要求块数据之后紧跟一个空行（CRLF），否则说明块长度和数据对不上。
func expectBlankLine(w *wireReader) error {
	line, err := w.readLine(maxChunkLineBytes)
	if errors.Is(err, errLineTooLong) {
		return fmt.Errorf("块数据后缺少 CRLF，实际是超过 %d 字节的内容", maxChunkLineBytes)
	}
	if err != nil {
		return fmt.Errorf("读块数据后的换行: %w", err)
	}
	if line != "" {
		return fmt.Errorf("块数据后缺少 CRLF，实际是 %q", line)
	}
	return nil
}

// skipTrailers 读完 chunked 最后一块之后的尾部头，直到空行，内容丢弃。
func skipTrailers(w *wireReader) error {
	if _, err := readHeaderBlock(w, maxHTTPHeadBytes); err != nil {
		return fmt.Errorf("读尾部头: %w", err)
	}
	return nil
}

// writeHTTPRequest 把请求按 HTTP/1.x 原样写入连接：设了 Raw 就只写 Raw，
// 否则写请求行、头和体；不会自己补任何头（补头由 defaultRequestHeaders 在发送前做）。
func writeHTTPRequest(w io.Writer, req Request) error {
	if len(req.Raw) > 0 {
		_, err := w.Write(req.Raw)
		return err
	}
	method, version := req.Method, req.Version
	if method == "" {
		method = "GET"
	}
	if version == "" {
		version = "HTTP/1.1"
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "%s %s %s\r\n", method, req.Target, version)
	for _, h := range req.Headers {
		fmt.Fprintf(&buf, "%s: %s\r\n", h.Name, h.Value)
	}
	buf.WriteString("\r\n")
	buf.Write(req.Body)
	_, err := w.Write(buf.Bytes())
	return err
}

// writeHTTPResponse 写出一条 HTTP/1.1 应答，供 Hook 接收器使用：
// reason 为空时用标准原因短语；头里没有 Content-Length 就按体长补上；
// 头里没有 Connection 就补 keep-alive。
func writeHTTPResponse(w io.Writer, status int, reason string, headers []Header, body []byte) error {
	if reason == "" {
		reason = http.StatusText(status)
	}
	hs := append([]Header(nil), headers...)
	if !hasHeader(hs, "Content-Length") {
		hs = append(hs, Header{Name: "Content-Length", Value: strconv.Itoa(len(body))})
	}
	if !hasHeader(hs, "Connection") {
		hs = append(hs, Header{Name: "Connection", Value: "keep-alive"})
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "HTTP/1.1 %d %s\r\n", status, reason)
	for _, h := range hs {
		fmt.Fprintf(&buf, "%s: %s\r\n", h.Name, h.Value)
	}
	buf.WriteString("\r\n")
	buf.Write(body)
	_, err := w.Write(buf.Bytes())
	return err
}

// hasHeader 判断头列表里是否有某个名字（不区分大小写）。
func hasHeader(headers []Header, name string) bool {
	for _, h := range headers {
		if strings.EqualFold(h.Name, name) {
			return true
		}
	}
	return false
}

// readHTTPRequest 从连接读入一条 HTTP 请求（Hook 接收器用）：
// 请求行必须是「方法 目标 HTTP/x.y」三段；体按 chunked 或 Content-Length 读，
// 两者都没有就没有体；体超过 maxBody 字节报错。
func readHTTPRequest(r *bufio.Reader, maxBody int) (Request, error) {
	w := &wireReader{br: r}
	line, err := w.readLine(maxHTTPHeadBytes)
	if errors.Is(err, errLineTooLong) {
		return Request{}, fmt.Errorf("请求行超过 %d 字节", maxHTTPHeadBytes)
	}
	if err != nil {
		return Request{}, err
	}
	req, err := parseRequestLine(line)
	if err != nil {
		return Request{}, err
	}
	req.Headers, err = readHeaderBlock(w, maxHTTPHeadBytes-len(line))
	if err != nil {
		return Request{}, fmt.Errorf("读请求头: %w", err)
	}
	if hasChunkedEncoding(req.Headers) {
		req.Body, err = readChunkedBody(w, maxBody)
		return req, err
	}
	length, found, err := parseContentLength(req.Headers)
	if err != nil {
		return Request{}, err
	}
	if found && length > maxBody {
		return Request{}, fmt.Errorf("请求体 %d 字节超过上限 %d 字节", length, maxBody)
	}
	if found {
		req.Body, err = w.readFull(length)
	}
	return req, err
}

// parseRequestLine 解析「方法 目标 HTTP/x.y」，缺段或版本不是 HTTP/ 开头都算畸形。
func parseRequestLine(line string) (Request, error) {
	parts := strings.Split(line, " ")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || !strings.HasPrefix(parts[2], "HTTP/") {
		return Request{}, fmt.Errorf("请求行畸形: %q", line)
	}
	return Request{Method: parts[0], Target: parts[1], Version: parts[2]}, nil
}
