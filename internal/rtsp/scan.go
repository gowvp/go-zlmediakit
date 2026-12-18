// Package rtsp 实现 RTSP 协议层的纯逻辑：SDP 解析、SDP 到轨道的映射、请求分帧。
// 对外效果（哪些 SDP 能被接受、解析出哪些轨道、各轨道的参数）和官方 ZLMediaKit 一致，
// 金样来自 testdata/golden/rtsp/sdp。
package rtsp

import "strings"

// scanner 复刻 C 语言 sscanf 里 SDP 解析用到的三种转换（%d、%N[^x]、字面字符），
// 这样 m= 行、rtpmap 行的各种畸形写法（缺字段、超长、带符号）和官方版取舍一致。
type scanner struct {
	s string
	i int
}

// newScanner 创建扫描器。C 字符串遇到第一个 NUL 就结束，所以这里同样截断。
func newScanner(s string) *scanner {
	return &scanner{s: cstr(s)}
}

// cstr 按 C 字符串语义截断到第一个 NUL。官方版对 SDP 文字多处用 const char* 处理，
// 带 NUL 的畸形输入只有前半段有效。
func cstr(s string) string {
	if i := strings.IndexByte(s, 0); i >= 0 {
		return s[:i]
	}
	return s
}

// isCSpace 判断 C 语言 isspace 认定的空白：空格、\t、\n、\v、\f、\r。
func isCSpace(c byte) bool {
	return c == ' ' || (c >= '\t' && c <= '\r')
}

// skipSpace 对应格式串里的空格：跳过任意个空白。
func (c *scanner) skipSpace() {
	for c.i < len(c.s) && isCSpace(c.s[c.i]) {
		c.i++
	}
}

// lit 对应格式串里的字面字符：下一个字符必须相同，成功才前进。
func (c *scanner) lit(b byte) bool {
	if c.i < len(c.s) && c.s[c.i] == b {
		c.i++
		return true
	}
	return false
}

// scanInt 对应 %d：先跳过空白，再读可选正负号和至少一位十进制数字。
// glibc 的做法是先按 long 解析并在溢出时截到边界值，再强转成 int，所以超大数会变成 -1 或被截断。
func (c *scanner) scanInt() (int, bool) {
	c.skipSpace()
	neg := false
	if c.i < len(c.s) && (c.s[c.i] == '+' || c.s[c.i] == '-') {
		neg = c.s[c.i] == '-'
		c.i++
	}
	start := c.i
	var v uint64
	overflow := false
	for ; c.i < len(c.s) && c.s[c.i] >= '0' && c.s[c.i] <= '9'; c.i++ {
		d := uint64(c.s[c.i] - '0')
		if v > (1<<63-1-d)/10 {
			overflow = true
		} else {
			v = v*10 + d
		}
	}
	if c.i == start {
		return 0, false
	}
	return clampToInt32(v, neg, overflow), true
}

// clampToInt32 把 long 范围内的值强转成 32 位 int；溢出 long 时先取 long 的边界值。
func clampToInt32(v uint64, neg, overflow bool) int {
	var l int64
	switch {
	case overflow && neg:
		l = -1 << 63
	case overflow:
		l = 1<<63 - 1
	case neg:
		l = -int64(v)
	default:
		l = int64(v)
	}
	return int(int32(l))
}

// scanUntil 对应 %N[^x]：最多读 max 个字符，遇到 stop 里任一字符就停；至少要读到 1 个字符才算成功。
func (c *scanner) scanUntil(max int, stop string) (string, bool) {
	start := c.i
	for c.i < len(c.s) && c.i-start < max && !strings.ContainsRune(stop, rune(c.s[c.i])) {
		c.i++
	}
	if c.i == start {
		return "", false
	}
	return c.s[start:c.i], true
}
