package httpfile

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/httpx"
)

const (
	// rangeUnitPrefix 是 Range 头里取起点时找的前缀：官方版不核对它是不是行首，也不管单位是不是 bytes。
	rangeUnitPrefix = "bytes="
)

// replyFile 回复一个文件：先过访问控制（不通过回 401），再按 Range 头决定整个发送还是只发一段。
// 播放 HLS 的请求（/hls.m3u8 结尾）走专门的流程，带着 HLS 播放 Cookie 的切片请求要从 HLS 保存目录取文件并统计流量。
func (h *Handler) replyFile(r *httpx.Request, tg target) httpx.Reply {
	tg = h.markHLS(tg)
	errMsg, cookie := h.canAccess(r, tg, false)
	if errMsg != "" {
		return withCookie(httpx.Reply{Status: http.StatusUnauthorized, ContentType: "text/html", Body: []byte(errMsg)}, cookie)
	}
	if tg.hls {
		return h.replyIndex(r, tg, cookie)
	}
	if hs := hlsStateOf(cookie); hs != nil {
		return h.replySegment(r, tg, cookie, hs)
	}
	return withCookie(h.sendFile(r, tg.filePath), cookie)
}

// sendFile 打开文件并生成响应；打不开（不存在、没权限）回 404 页。
// 有 Range 头就一律是 206（或 416）：起点和终点的取法照官方版，写错的值按 0 算。
func (h *Handler) sendFile(r *httpx.Request, p string) httpx.Reply {
	snap := h.cfg.Snapshot()
	ctype := httpx.FileContentType(p) + "; charset=" + snap.Get("http.charSet")
	f, err := os.Open(filepath.FromSlash(p))
	if err != nil {
		return h.notFound()
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close() // 尽力清理：读不到文件信息，按打不开处理
		return h.notFound()
	}
	size := fi.Size()
	rep := httpx.Reply{Status: http.StatusOK, Headers: []httpx.Header{{Name: "Content-Type", Value: ctype}}}
	start, length := int64(0), size
	if rng := r.Header.Get("Range"); rng != "" {
		var ok bool
		if start, length, ok = parseRange(rng, size); !ok {
			_ = f.Close() // 尽力清理：范围不合法，不发文件内容
			rep.Status = http.StatusRequestedRangeNotSatisfiable
			rep.Headers = append(rep.Headers, httpx.Header{Name: "Content-Range", Value: fmt.Sprintf("bytes */%d", size)})
			return rep
		}
		rep.Status = http.StatusPartialContent
		rep.Headers = append(rep.Headers, httpx.Header{Name: "Content-Range", Value: fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, size)})
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		_ = f.Close() // 尽力清理：定位失败，按打不开处理
		return h.notFound()
	}
	rep.BodyReader, rep.BodySize = f, length
	return rep
}

// parseRange 按官方版规则解析 Range 头，返回起点和长度；范围不满足时 ok 为假（应回 416）。
// 起点是 bytes= 和之后第一个 - 之间的数，终点是头里第一个 - 之后的数；任何一段缺失或写错都按 0，
// 终点为 0 表示一直到文件末尾，超过文件末尾的终点收缩到末尾。
func parseRange(header string, size int64) (start, length int64, ok bool) {
	var first string
	if _, after, found := strings.Cut(header, rangeUnitPrefix); found {
		if before, _, hasDash := strings.Cut(after, "-"); hasDash {
			first = before
		}
	}
	start = atoll(first)
	_, last, _ := strings.Cut(header, "-")
	end := atoll(last)
	if end == 0 {
		end = size - 1
	}
	if start < 0 || end < start || start >= size {
		return 0, 0, false
	}
	end = min(end, size-1)
	return start, end - start + 1, true
}

// atoll 按 C 的 atoll 取字符串开头的整数：跳过前面的空白，认正负号，遇到非数字就停，一个数字都没有是 0；溢出时取极值。
func atoll(s string) int64 {
	s = strings.TrimLeft(s, " \t\n\v\f\r")
	end := 0
	if end < len(s) && (s[end] == '+' || s[end] == '-') {
		end++
	}
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	n, err := strconv.ParseInt(s[:end], 10, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0
	}
	return n
}
