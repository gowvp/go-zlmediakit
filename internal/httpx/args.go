package httpx

import (
	"slices"
	"strings"
)

const (
	// pairDelim 和 keyDelim 是 URL 查询串与表单体里键值对、键和值之间的分隔符。
	pairDelim = "&"
	keyDelim  = "="

	// trimChars 是解析参数时去掉键和值两端的字符，和官方版 trim 的默认值一致。
	trimChars = " \r\n\t"

	// hexDigits 是百分号编码用的十六进制字符（大写）。
	hexDigits = "0123456789ABCDEF"

	// invalidDecoded 是官方版里表示“解码失败”的值（signed char 的 -1），所以 %FF 也被当成失败。
	invalidDecoded = 0xff

	// 下面三个是 URL 编码、解码时按官方版规则原样保留的符号。
	pathEncodeKeep    = "!#&'*+:=?@/._-$,;~()"
	componentKeep     = "!'()*-._~"
	pathDecodeKeepRaw = "#$&+,/:;=?@"
)

// Arg 是一个键值对。
type Arg struct {
	Key   string
	Value string
}

// Args 是一组参数，顺序和官方版 StrCaseMap 的遍历顺序一致：键不区分大小写（只看 ASCII）排序，同名键按出现先后。
// 同名键都保留，Get 返回最先出现的那个。
type Args []Arg

// Get 返回名字（不区分大小写）对应的第一个值；没有这个名字时第二个返回值是 false。
func (a Args) Get(name string) (string, bool) {
	for _, kv := range a {
		if equalFoldASCII(kv.Key, name) {
			return kv.Value, true
		}
	}
	return "", false
}

// ParseArgs 按官方版 Parser::parseArgs 解析 a=1&b=2 形式的串：用 pairDelim 分段，空段跳过，
// 第一个 keyDelim 之前是键、之后是值，键和值都去掉两端的空格、回车、换行、制表符；
// 没有 keyDelim 的段整段当键、值为空（去空白后为空则丢弃）。这里不做百分号解码。
func ParseArgs(s, pair, key string) Args {
	var out Args
	for seg := range strings.SplitSeq(s, pair) {
		if seg == "" {
			continue
		}
		if k, v, ok := strings.Cut(seg, key); ok {
			out = append(out, Arg{strings.Trim(k, trimChars), strings.Trim(v, trimChars)})
			continue
		}
		if k := strings.Trim(seg, trimChars); k != "" {
			out = append(out, Arg{Key: k})
		}
	}
	slices.SortStableFunc(out, func(x, y Arg) int { return compareFoldASCII(x.Key, y.Key) })
	return out
}

// ParseQuery 解析请求行里 ? 之后的查询串：先按 & 和 = 拆开，再只对值做 URLDecodeComponent（键不解码，和官方版一致）。
func ParseQuery(raw string) Args {
	args := ParseArgs(raw, pairDelim, keyDelim)
	for i := range args {
		args[i].Value = URLDecodeComponent(args[i].Value)
	}
	return args
}

// lowerASCII 把 A-Z 变成 a-z，其他字节不动，对应 C 语言区域下的 tolower。
func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// compareFoldASCII 按字节比较两个串，只把 ASCII 大写当小写，对应官方版 strcasecmp。
func compareFoldASCII(a, b string) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if x, y := lowerASCII(a[i]), lowerASCII(b[i]); x != y {
			return int(x) - int(y)
		}
	}
	return len(a) - len(b)
}

// equalFoldASCII 判断两个串在只忽略 ASCII 大小写时是否相等。
func equalFoldASCII(a, b string) bool { return compareFoldASCII(a, b) == 0 }

// hexValue 把一个十六进制字符转成数值，不是十六进制字符时返回 -1。
func hexValue(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// urlDecode 是百分号解码的公共部分，行为照搬官方版 UrlDecodeCommon 和 UrlDecodeComponent：
// % 后面不足两个字节时把剩下的全部原样保留；两个字节不是十六进制就原样保留这三个字符。
// component 为假（路径解码）时，解出的字符在 keepRaw 里也原样保留，而且 %00 一律保留
// （官方版用 strchr 判断，查 0 会命中字符串结尾）；component 为真时 + 变成空格，%00 照常解成 0 字节。
// 官方版把 %FF 的解码结果当成失败标记，所以两种解码里 %FF 都原样保留。
func urlDecode(s, keepRaw string, component bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		switch {
		case s[i] == '%':
			if i+3 > len(s) {
				b.WriteString(s[i:])
				return b.String()
			}
			hi, lo := hexValue(s[i+1]), hexValue(s[i+2])
			ch := byte(hi<<4 | lo)
			if hi < 0 || lo < 0 || ch == invalidDecoded || (!component && (ch == 0 || strings.IndexByte(keepRaw, ch) >= 0)) {
				b.WriteString(s[i : i+3])
			} else {
				b.WriteByte(ch)
			}
			i += 3
		case component && s[i] == '+':
			b.WriteByte(' ')
			i++
		default:
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

// URLDecodePath 解码 URL 路径：# $ & + , / : ; = ? @ 这些解出来会改变路径结构的字符不解码，+ 也不变成空格。
func URLDecodePath(s string) string { return urlDecode(s, pathDecodeKeepRaw, false) }

// URLDecodeComponent 解码查询串里的值：全部 %XX 都解，+ 变成空格；% 后不足两字节或不是十六进制就原样保留。
func URLDecodeComponent(s string) string { return urlDecode(s, "", true) }

// urlEncode 是百分号编码的公共部分：ASCII 字母数字和 keep 里的字符原样输出，其余字节编码成 %XX（大写十六进制）。
// 0 字节也原样输出：官方版用 strchr 判断保留字符，查 0 会命中字符串结尾。
func urlEncode(s, keep string) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == 0 || strings.IndexByte(keep, c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&0x0f])
	}
	return b.String()
}

// URLEncodePath 编码 URL 路径，保留 !#&'*+:=?@/._-$,;~() 这些字符。
func URLEncodePath(s string) string { return urlEncode(s, pathEncodeKeep) }

// URLEncodeComponent 编码查询串里的值，只保留 !'()*-._~ 这些字符。
func URLEncodeComponent(s string) string { return urlEncode(s, componentKeep) }
