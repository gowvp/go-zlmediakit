package webapi

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
)

const (
	// keyCharSet 是响应 Content-Type 里 charset 的配置键。
	keyCharSet = "http.charSet"

	// keyNotFound 是文件不存在时 404 页面内容的配置键。
	keyNotFound = "http.notFound"

	// rangePrefix 是 Range 请求头里字节范围的前缀。
	rangePrefix = "bytes="
)

// fileReply 描述一次文件响应：磁盘路径和要额外附带的响应头。
type fileReply struct {
	path  string
	extra []httpx.Header
}

// sendFile 回复一个磁盘文件，行为和官方版 responseFile 一致：
// 文件打不开返回 404 和配置里的 notFound 页面；Content-Type 按扩展名查表并带上字符集；
// 请求带 Range 时回 206（范围非法回 416）。响应体整体读进内存再发，因为核心的响应只支持字节切片。
func (c *call) sendFile(f fileReply) {
	snap := c.api.cfg.Snapshot()
	charset := "; charset=" + snap.Get(keyCharSet)
	headers := slices.Clone(f.extra)
	if !hasHeader(headers, "Content-Type") {
		headers = append(headers, httpx.Header{Name: "Content-Type", Value: httpx.FileContentType(f.path) + charset})
	}
	data, size, err := readRegularFile(f.path)
	if err != nil {
		headers = []httpx.Header{{Name: "Content-Type", Value: "text/html" + charset}}
		c.replyRaw(http.StatusNotFound, headers, []byte(snap.Get(keyNotFound)))
		return
	}
	status := http.StatusOK
	if rangeHeader := c.r.Header.Get("Range"); rangeHeader != "" {
		start, end, ok := parseRange(rangeHeader, size)
		if !ok {
			headers = append(headers, httpx.Header{Name: "Content-Range", Value: fmt.Sprintf("bytes */%d", size)})
			c.replyRaw(http.StatusRequestedRangeNotSatisfiable, headers, nil)
			return
		}
		status = http.StatusPartialContent
		headers = append(headers, httpx.Header{Name: "Content-Range", Value: fmt.Sprintf("bytes %d-%d/%d", start, end, size)})
		data = data[start : end+1]
	}
	c.replyRaw(status, headers, data)
}

// hasHeader 判断已组装的头里是否含有指定名字（大小写不敏感）。
func hasHeader(headers []httpx.Header, name string) bool {
	low := strings.ToLower(name)
	for _, h := range headers {
		if strings.EqualFold(h.Name, low) {
			return true
		}
	}
	return false
}

// readRegularFile 读出普通文件的全部内容；不存在、是目录或读失败都返回错误。
func readRegularFile(path string) (data []byte, size int64, err error) {
	fp, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer fp.Close() //nolint:errcheck // 尽力清理：只读句柄关闭失败不影响已读出的内容
	info, err := fp.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s 不是普通文件", path)
	}
	data, err = io.ReadAll(fp)
	return data, int64(len(data)), err
}

// parseRange 按官方版的规则解析 Range：起点取「bytes=」到第一个「-」之间的数字，
// 终点取第一个「-」之后的数字（后缀写法 bytes=-5 因此是 0 到 5）；终点为 0 表示到文件末尾；
// 起点为负、终点小于起点或起点不小于文件大小时不满足；终点超出文件时截到末尾。
func parseRange(header string, size int64) (start, end int64, ok bool) {
	if i := strings.Index(header, rangePrefix); i >= 0 {
		rest := header[i+len(rangePrefix):]
		if j := strings.IndexByte(rest, '-'); j >= 0 {
			start = config.Int64(rest[:j])
		}
	}
	if j := strings.IndexByte(header, '-'); j >= 0 {
		end = config.Int64(header[j+1:])
	}
	if end == 0 {
		end = size - 1
	}
	if start < 0 || end < start || start >= size {
		return 0, 0, false
	}
	return start, min(end, size-1), true
}

// replyRaw 直接按状态码、头和体回复（不是 JSON 接口响应），并标记本次调用已回复。
func (c *call) replyRaw(status int, headers []httpx.Header, body []byte) {
	c.replied = true
	c.api.hs.Respond(c.w, c.r.Request, httpx.Reply{Status: status, Headers: headers, Body: body})
}

// replyText 回复一段纯文本，用于下载接口的 401 提示；官方版这类响应不带任何自定义头。
func (c *call) replyText(status int, text string) {
	c.replyRaw(status, nil, []byte(text))
}
