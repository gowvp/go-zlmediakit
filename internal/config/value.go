package config

import (
	"math"
	"strconv"
)

// 本文件实现配置值（字符串）到数字、布尔的转换。
// 官方版把配置值交给 C++ 的 stringstream 解析：前导空白会被跳过、解析到第一个非法字符就停、
// 超出范围或完全不是数字时得到 0。这些规则会直接决定真实配置的效果（比如 "12abc" 是 12、
// "yes" 是 false），所以这里逐项按官方版实测结果（testdata/golden/probes/mini_variant.json）实现。

// intBits64 是 64 位整数的位宽，用来单独处理「全 1 掩码」，避免移位溢出。
const intBits64 = 64

// isSpace 判断是否为 C 语言环境下 isspace 认定的空白：空格、\t、\n、\v、\f、\r。
func isSpace(c byte) bool {
	return c == ' ' || (c >= '\t' && c <= '\r')
}

// isDigit 判断是否为 ASCII 数字。
func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// asciiLower 只把 ASCII 大写字母转成小写，其余字节原样保留。
// 官方版按 C 语言环境逐字节转小写；不用 strings.ToLower 是因为它会按 Unicode 折叠，
// 比如把「ſ」之类的字符也当成字母，和官方版不一致。
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// skipSpaces 返回 s 中第一个非空白字符的下标（全是空白时返回 len(s)）。
func skipSpaces(s string) int {
	i := 0
	for i < len(s) && isSpace(s[i]) {
		i++
	}
	return i
}

// intLimit 返回「绝对值」允许的上限：有符号数负数时是 2^(bits-1)，正数时是 2^(bits-1)-1，
// 无符号数是 2^bits-1。
func intLimit(bits int, signed, neg bool) uint64 {
	switch {
	case !signed && bits == intBits64:
		return math.MaxUint64
	case !signed:
		return 1<<bits - 1
	case neg:
		return 1 << (bits - 1)
	default:
		return 1<<(bits-1) - 1
	}
}

// extractInt 按官方版的规则从 s 里读出一个整数，返回它在 bits 位宽下的补码位模式。
// 规则：先跳过前导空白，再读可选的 +/-，然后读十进制数字，遇到第一个非数字就停（所以 "0x10" 是 0）；
// 没有任何数字、或者绝对值超过该类型上限时整体按失败处理，得到 0；
// 无符号类型允许负号，结果按位宽取补码（"-1" 读成 uint32 是 4294967295）。
func extractInt(s string, bits int, signed bool) uint64 {
	i := skipSpaces(s)
	neg := false
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		neg = s[i] == '-'
		i++
	}
	start := i
	limit := intLimit(bits, signed, neg)
	var mag uint64
	for ; i < len(s) && isDigit(s[i]); i++ {
		d := uint64(s[i] - '0')
		if mag > (limit-d)/10 {
			return 0
		}
		mag = mag*10 + d
	}
	if i == start {
		return 0
	}
	if neg {
		mag = -mag
	}
	if bits == intBits64 {
		return mag
	}
	return mag & (1<<bits - 1)
}

// extractFloat 按官方版的规则从 s 里读出一个浮点数。
// 规则：跳过前导空白；依次接受可选符号、整数部分、一个小数点、小数部分、
// 以及「出现过数字之后」的 e/E 指数（带可选符号）；其余字符都不属于数字，读到这里就停。
// 收集到的文本再按十进制浮点解析，解析失败（比如 "1e"、"."）或超出 bits 位宽能表示的范围时得到 0。
func extractFloat(s string, bits int) float64 {
	i := skipSpaces(s)
	var num []byte
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		num = append(num, s[i])
		i++
	}
	seenDigit, seenDot, seenExp := false, false, false
	for ; i < len(s); i++ {
		c := s[i]
		switch {
		case isDigit(c):
			seenDigit = true
			num = append(num, c)
		case c == '.' && !seenDot && !seenExp:
			seenDot = true
			num = append(num, c)
		case (c == 'e' || c == 'E') && !seenExp && seenDigit:
			seenExp = true
			num = append(num, 'e')
			if i+1 < len(s) && (s[i+1] == '+' || s[i+1] == '-') {
				i++
				num = append(num, s[i])
			}
		default:
			return parseFloatOrZero(num, bits)
		}
	}
	return parseFloatOrZero(num, bits)
}

// parseFloatOrZero 把收集到的数字文本解析成浮点数，任何错误（含超出范围）都得到 0。
func parseFloatOrZero(num []byte, bits int) float64 {
	v, err := strconv.ParseFloat(string(num), bits)
	if err != nil {
		return 0
	}
	return v
}

// Bool 把配置值转成布尔。
// 空串或数字开头的值按整数读：只有 0 和 1 有效（1 为 true），其余（比如 2）得到 false；
// 其他情况下不区分大小写的 "true"、"false" 直接生效；剩下的（比如 "yes"、" true"）也按整数读，
// 读不出来就是 false。
func Bool(s string) bool {
	if s == "" || isDigit(s[0]) {
		return extractInt(s, intBits64, true) == 1
	}
	switch asciiLower(s) {
	case "true":
		return true
	case "false":
		return false
	}
	return extractInt(s, intBits64, true) == 1
}

// Int 把配置值转成 32 位有符号整数，读不出来或超范围得到 0。
func Int(s string) int {
	return int(int32(extractInt(s, 32, true)))
}

// Int64 把配置值转成 64 位有符号整数，读不出来或超范围得到 0。
func Int64(s string) int64 {
	return int64(extractInt(s, intBits64, true))
}

// Uint8 把配置值转成 8 位无符号整数：官方版先按 32 位有符号整数读，再只保留低 8 位，
// 所以 "300" 是 44、"-1" 是 255。
func Uint8(s string) uint8 {
	return uint8(extractInt(s, 32, true))
}

// Uint16 把配置值转成 16 位无符号整数，超过 65535 得到 0，负数按补码回绕。
func Uint16(s string) uint16 {
	return uint16(extractInt(s, 16, false))
}

// Uint32 把配置值转成 32 位无符号整数，超范围得到 0，负数按补码回绕。
func Uint32(s string) uint32 {
	return uint32(extractInt(s, 32, false))
}

// Uint64 把配置值转成 64 位无符号整数，超范围得到 0，负数按补码回绕。
func Uint64(s string) uint64 {
	return extractInt(s, intBits64, false)
}

// Float32 把配置值转成 32 位浮点数，读不出来或超范围得到 0。
func Float32(s string) float32 {
	return float32(extractFloat(s, 32))
}

// Float64 把配置值转成 64 位浮点数，读不出来或超范围得到 0。
func Float64(s string) float64 {
	return extractFloat(s, intBits64)
}
