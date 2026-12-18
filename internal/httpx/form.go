package httpx

import (
	"io"
	"net/http"
	"strings"
)

// formContentType 是表单提交的 Content-Type 前缀；官方版只认以它开头（区分大小写）的请求。
const formContentType = "application/x-www-form-urlencoded"

// FormArgs 读取并解析表单提交的请求体：Content-Type 以 application/x-www-form-urlencoded 开头时，
// 把请求体当作查询串解析（规则同 ParseArgs，值做百分号解码、+ 变空格）；其他类型（含大小写不同、缺失、multipart）
// 一律返回空参数集且不读请求体。请求体大小已由 Server 按 http.maxReqSize 限制在内存可接受的范围内。
func FormArgs(r *http.Request) (Args, error) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), formContentType) {
		return Args{}, nil
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return Args{}, err
	}
	return ParseQuery(string(body)), nil
}
