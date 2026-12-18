package rtsp

import (
	"bytes"
	"errors"
	"strings"
)

// ErrBadRequest 表示请求头无法解析（缺空格、缺冒号、空行位置不对等）。
// 官方版在握手阶段遇到它会直接断开连接。
var ErrBadRequest = errors.New("rtsp: 请求头格式错误")

// Request 是一个完整的 RTSP 请求。方法、地址、协议版本都按原样保存，不做合法性判断：
// 官方版对方法大小写敏感，对协议版本不校验，由会话层决定怎么应答。
type Request struct {
	// Method 是请求方法，原样保存（区分大小写）。
	Method string
	// URL 是请求地址，不含 "?" 之后的查询串。
	URL string
	// Query 是 "?" 之后的内容，没有时为空。
	Query string
	// Proto 是请求行第二个空格之后的全部内容，通常是 "RTSP/1.0"。
	Proto string
	// Headers 按出现顺序保存头部，键值两端已去掉空白。
	Headers [][2]string
	// Body 是 Content-Length 指定的正文。
	Body []byte
}

// Header 按不区分大小写的键查头部，同名时取第一个，没有时返回空串，和官方版一致。
func (r *Request) Header(name string) string {
	for _, h := range r.Headers {
		if strings.EqualFold(h[0], name) {
			return h[1]
		}
	}
	return ""
}

// CSeq 返回 CSeq 头的数值。官方用 atoi 读取：读不出数字得 0，超出 32 位的数按 32 位截断。
func (r *Request) CSeq() int {
	return atoi(r.Header("CSeq"))
}

// atoi 复刻 C 的 atoi：跳过前导空白，读可选符号和数字，读不出得 0，结果截成 32 位。
func atoi(s string) int {
	if v, ok := newScanner(s).scanInt(); ok {
		return v
	}
	return 0
}

// parseRequestHead 解析请求头文本（请求行加头部，到空行为止）。
// 官方的解析器按 C 字符串逐行处理，所以文本里出现 NUL 时只有 NUL 之前的部分有效。
func parseRequestHead(raw []byte) (*Request, error) {
	text := cstr(string(raw))
	line, rest, ok := nextLine(text)
	if !ok {
		return nil, ErrBadRequest
	}
	req, err := parseRequestLine(line)
	if err != nil {
		return nil, err
	}
	for !strings.HasPrefix(rest, "\r\n") {
		if line, rest, ok = nextLine(rest); !ok {
			return nil, ErrBadRequest
		}
		if err := req.addHeader(line); err != nil {
			return nil, err
		}
	}
	return req, nil
}

// nextLine 取出下一行（去掉行尾的 \n 或 \r\n），剩余文本是下一行的开头。
// 没有换行符、或者是空行（只有 \n）时失败；"\r\n" 空行会通过这里，由调用方在请求行或冒号检查时拒绝。
func nextLine(s string) (line, rest string, ok bool) {
	i := strings.IndexByte(s, '\n')
	if i <= 0 {
		return "", "", false
	}
	rest = s[i+1:]
	line = s[:i]
	line = strings.TrimSuffix(line, "\r")
	return line, rest, true
}

// parseRequestLine 按 "方法 地址 协议" 拆请求行：方法和地址之间、地址和协议之间各用一个空格，
// 方法不能为空；地址里的 "?" 把查询串切开。协议部分是第二个空格之后的全部内容。
func parseRequestLine(line string) (*Request, error) {
	method, rest, ok := strings.Cut(line, " ")
	if !ok || method == "" {
		return nil, ErrBadRequest
	}
	url, proto, ok := strings.Cut(rest, " ")
	if !ok {
		return nil, ErrBadRequest
	}
	req := &Request{Method: method, Proto: proto}
	req.URL, req.Query, _ = strings.Cut(url, "?")
	return req, nil
}

// addHeader 解析 "键: 值"：必须有冒号且冒号前不能为空；冒号后如果紧跟一个空格就跳过它，
// 键和值两端再去掉空白。
func (r *Request) addHeader(line string) error {
	k, v, ok := strings.Cut(line, ":")
	if !ok || k == "" {
		return ErrBadRequest
	}
	v = strings.TrimPrefix(v, " ")
	r.Headers = append(r.Headers, [2]string{strings.Trim(k, sdpTrimChars), strings.Trim(v, sdpTrimChars)})
	return nil
}

// headEnd 判断文本里有没有请求头结束标记 "\r\n\r\n"，只在第一个 NUL 之前找（C 字符串语义），
// 返回标记之后的位置。
func headEnd(b []byte) (int, bool) {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	i := bytes.Index(b, []byte("\r\n\r\n"))
	if i < 0 {
		return 0, false
	}
	return i + 4, true
}
