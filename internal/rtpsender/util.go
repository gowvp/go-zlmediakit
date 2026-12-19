package rtpsender

import (
	"errors"
	"strconv"
	"strings"
)

// ErrSSRC 保留官方十进制解析失败时的错误文字，接口返回异常码。
var ErrSSRC = errors.New("stoll")

// parseSSRC 接受有符号十进制前缀，再取低 32 位，和官方 stoll 赋给 RTP 头的规则一致。
func parseSSRC(s string) (uint32, error) {
	s = strings.TrimLeft(s, " \r\n\t\v\f")
	n := 0
	if len(s) > 0 && (s[0] == '+' || s[0] == '-') {
		n++
	}
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	v, err := strconv.ParseInt(s[:n], 10, 64)
	if err != nil {
		return 0, ErrSSRC
	}
	return uint32(v), nil
}
