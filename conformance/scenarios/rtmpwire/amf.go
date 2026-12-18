// Package rtmpwire 是 RTMP 对照用例用的“线上字节”工具：按协议规范从零拼出客户端要发的字节，
// 并把服务端回来的字节还原成消息。它不依赖被测实现，也不借用任何第三方 RTMP 库，
// 这样被测实现里的错误不会被测试代码里同样的错误掩盖。
package rtmpwire

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"unicode/utf8"
)

// AMF0 类型标记，数值来自 Adobe 的 AMF0 规范。
const (
	MarkerNumber      = 0x00
	MarkerBoolean     = 0x01
	MarkerString      = 0x02
	MarkerObject      = 0x03
	MarkerMovieClip   = 0x04
	MarkerNull        = 0x05
	MarkerUndefined   = 0x06
	MarkerReference   = 0x07
	MarkerECMAArray   = 0x08
	MarkerObjectEnd   = 0x09
	MarkerStrictArray = 0x0a
	MarkerDate        = 0x0b
	MarkerLongString  = 0x0c
	MarkerUnsupported = 0x0d
	MarkerRecordSet   = 0x0e
	MarkerXMLDocument = 0x0f
	MarkerTypedObject = 0x10
	MarkerSwitchAMF3  = 0x11
)

// maxDecodeDepth 是解码服务端消息时允许的嵌套层数，只是防止畸形数据把测试代码栈打爆。
const maxDecodeDepth = 128

// Pair 是对象或 ECMA 数组里的一个键值对，值已经是编码好的 AMF0 字节。
type Pair struct {
	Key string
	Val []byte
}

// P 构造一个键值对。
func P(key string, val []byte) Pair { return Pair{Key: key, Val: val} }

// Cat 把若干段字节按顺序拼成一段。
func Cat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// Num 编码 AMF0 数字（8 字节大端 IEEE754）。
func Num(f float64) []byte {
	b := make([]byte, 9)
	b[0] = MarkerNumber
	binary.BigEndian.PutUint64(b[1:], math.Float64bits(f))
	return b
}

// Bool 编码 AMF0 布尔。
func Bool(v bool) []byte {
	if v {
		return []byte{MarkerBoolean, 1}
	}
	return []byte{MarkerBoolean, 0}
}

// Str 编码 AMF0 字符串（2 字节长度）；s 超过 65535 字节时调用方应改用 LongStr。
func Str(s string) []byte {
	return Cat([]byte{MarkerString, byte(len(s) >> 8), byte(len(s))}, []byte(s))
}

// StrLen 编码 AMF0 字符串但长度字段由调用方指定，用来构造“长度字段与实际内容不符”的畸形数据。
func StrLen(declared uint16, s string) []byte {
	return Cat([]byte{MarkerString, byte(declared >> 8), byte(declared)}, []byte(s))
}

// LongStr 编码 AMF0 长字符串（4 字节长度）。
func LongStr(s string) []byte {
	b := []byte{MarkerLongString, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(b[1:], uint32(len(s)))
	return Cat(b, []byte(s))
}

// Null 编码 AMF0 null。
func Null() []byte { return []byte{MarkerNull} }

// Undef 编码 AMF0 undefined。
func Undef() []byte { return []byte{MarkerUndefined} }

// Ref 编码 AMF0 引用（2 字节对象索引）。
func Ref(index uint16) []byte { return []byte{MarkerReference, byte(index >> 8), byte(index)} }

// Date 编码 AMF0 日期：8 字节毫秒时间戳加 2 字节时区。
func Date(ms float64, zone int16) []byte {
	b := make([]byte, 11)
	b[0] = MarkerDate
	binary.BigEndian.PutUint64(b[1:9], math.Float64bits(ms))
	binary.BigEndian.PutUint16(b[9:], uint16(zone))
	return b
}

// key 编码对象键：2 字节长度加内容，没有类型标记。
func key(k string) []byte {
	return Cat([]byte{byte(len(k) >> 8), byte(len(k))}, []byte(k))
}

// ObjectEnd 是对象结束序列：空键加结束标记。
func ObjectEnd() []byte { return []byte{0, 0, MarkerObjectEnd} }

// Obj 编码 AMF0 对象，键值对按给定顺序写出。
func Obj(pairs ...Pair) []byte {
	out := []byte{MarkerObject}
	for _, p := range pairs {
		out = append(out, key(p.Key)...)
		out = append(out, p.Val...)
	}
	return append(out, ObjectEnd()...)
}

// ECMA 编码 AMF0 ECMA 数组：4 字节关联数量加对象体；数量写实际的键值对数。
func ECMA(pairs ...Pair) []byte {
	return ECMACount(uint32(len(pairs)), pairs...)
}

// ECMACount 编码 ECMA 数组但关联数量由调用方指定。
func ECMACount(count uint32, pairs ...Pair) []byte {
	out := []byte{MarkerECMAArray, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(out[1:], count)
	for _, p := range pairs {
		out = append(out, key(p.Key)...)
		out = append(out, p.Val...)
	}
	return append(out, ObjectEnd()...)
}

// Strict 编码 AMF0 严格数组：4 字节元素个数加依次排列的元素，没有结束标记。
func Strict(vals ...[]byte) []byte {
	return StrictCount(uint32(len(vals)), vals...)
}

// StrictCount 编码严格数组但元素个数由调用方指定。
func StrictCount(count uint32, vals ...[]byte) []byte {
	out := []byte{MarkerStrictArray, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(out[1:], count)
	for _, v := range vals {
		out = append(out, v...)
	}
	return out
}

// NestedObjects 返回嵌套 depth 层的对象：最外层算第 1 层，最内层是空对象；每一层只有一个键 "k"。
func NestedObjects(depth int) []byte {
	return nested(depth, func(inner []byte) []byte { return Obj(P("k", inner)) }, Obj())
}

// NestedECMA 返回嵌套 depth 层的 ECMA 数组，结构同 NestedObjects。
func NestedECMA(depth int) []byte {
	return nested(depth, func(inner []byte) []byte { return ECMA(P("k", inner)) }, ECMA())
}

// NestedStrict 返回嵌套 depth 层的严格数组：每一层只有一个元素，最内层是空数组。
func NestedStrict(depth int) []byte {
	return nested(depth, func(inner []byte) []byte { return Strict(inner) }, Strict())
}

// nested 由内向外包 depth-1 层，innermost 是第 depth 层。
func nested(depth int, wrap func([]byte) []byte, innermost []byte) []byte {
	cur := innermost
	for i := 1; i < depth; i++ {
		cur = wrap(cur)
	}
	return cur
}

// AMF3Str 编码 AMF3 字符串：标记 0x06，长度用 U29（长度*2+1），后面是内容；长度超过 127 时用多字节 U29。
func AMF3Str(s string) []byte {
	return Cat([]byte{0x06}, u29(uint32(len(s))<<1|1), []byte(s))
}

// u29 按 AMF3 的可变长整数规则编码（最多 4 字节，第 4 字节用满 8 位）。
func u29(v uint32) []byte {
	switch {
	case v < 0x80:
		return []byte{byte(v)}
	case v < 0x4000:
		return []byte{byte(v>>7) | 0x80, byte(v & 0x7f)}
	case v < 0x200000:
		return []byte{byte(v>>14) | 0x80, byte(v>>7) | 0x80, byte(v & 0x7f)}
	default:
		return []byte{byte(v>>22) | 0x80, byte(v>>15) | 0x80, byte(v>>8) | 0x80, byte(v)}
	}
}

// Undefined 是解码结果里 AMF0 undefined 的表示，JSON 里写成 {"undefined": true}。
type Undefined struct{}

// MarshalText 让 undefined 在 JSON 里显示成固定文字，不会和字符串混淆。
func (Undefined) MarshalText() ([]byte, error) { return []byte("<undefined>"), nil }

// Decode 把服务端发来的一段 AMF0 数据解成值的列表：对象和 ECMA 数组是 map，严格数组是切片，
// 数字是 float64，undefined 是 Undefined；遇到不认识的标记或数据不够，把已解出的值加上一个
// 描述问题的字符串返回，这样差异能直接在金样里看到。
func Decode(b []byte) []any {
	var out []any
	pos := 0
	for pos < len(b) {
		v, n, err := decodeValue(b[pos:], 0)
		if err != nil {
			return append(out, fmt.Sprintf("<解码失败 偏移 %d: %v; 剩余 %s>", pos, err, hex.EncodeToString(b[pos:])))
		}
		out = append(out, v)
		pos += n
	}
	return out
}

// decodeValue 解一个值，返回值、消耗的字节数和错误。
func decodeValue(b []byte, depth int) (any, int, error) {
	if depth > maxDecodeDepth {
		return nil, 0, fmt.Errorf("嵌套超过 %d 层", maxDecodeDepth)
	}
	if len(b) == 0 {
		return nil, 0, fmt.Errorf("数据不够")
	}
	switch b[0] {
	case MarkerNumber:
		return decodeNumber(b)
	case MarkerBoolean:
		if len(b) < 2 {
			return nil, 0, fmt.Errorf("数据不够")
		}
		return b[1] != 0, 2, nil
	case MarkerString:
		return decodeString(b, 2)
	case MarkerLongString:
		return decodeString(b, 4)
	case MarkerNull:
		return nil, 1, nil
	case MarkerUndefined:
		return Undefined{}, 1, nil
	case MarkerObject:
		return decodeObject(b, 1, depth, false)
	case MarkerECMAArray:
		return decodeObject(b, 5, depth, true)
	case MarkerStrictArray:
		return decodeStrict(b, depth)
	}
	return nil, 0, fmt.Errorf("不认识的标记 0x%02x", b[0])
}

// decodeNumber 解 AMF0 数字；NaN 和无穷写成字符串，因为 JSON 表示不了。
func decodeNumber(b []byte) (any, int, error) {
	if len(b) < 9 {
		return nil, 0, fmt.Errorf("数据不够")
	}
	f := math.Float64frombits(binary.BigEndian.Uint64(b[1:9]))
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return fmt.Sprintf("<%v>", f), 9, nil
	}
	return f, 9, nil
}

// decodeString 解字符串；lenBytes 是长度字段的字节数（2 或 4）。
func decodeString(b []byte, lenBytes int) (any, int, error) {
	if len(b) < 1+lenBytes {
		return nil, 0, fmt.Errorf("数据不够")
	}
	var n uint64
	for _, c := range b[1 : 1+lenBytes] {
		n = n<<8 | uint64(c)
	}
	if uint64(len(b)-1-lenBytes) < n {
		return nil, 0, fmt.Errorf("字符串长度 %d 超出剩余数据", n)
	}
	end := 1 + lenBytes + int(n)
	return textOrHex(b[1+lenBytes : end]), end, nil
}

// textOrHex 把字节当文本返回；不是合法 UTF-8 时写成 <hex:…>，保证金样里不会丢字节。
func textOrHex(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return "<hex:" + hex.EncodeToString(b) + ">"
}

// ecmaCountKey 是 ECMA 数组解码结果里记录“声明的关联数量”的特殊键，用来把它和普通对象区分开，
// 也能看出数量字段写的是多少。
const ecmaCountKey = "<ecma_count>"

// decodeObject 解对象或 ECMA 数组：head 是类型标记加可能的 4 字节数量的总长度。
func decodeObject(b []byte, head, depth int, ecma bool) (any, int, error) {
	if len(b) < head {
		return nil, 0, fmt.Errorf("数据不够")
	}
	m := map[string]any{}
	if ecma {
		m[ecmaCountKey] = float64(binary.BigEndian.Uint32(b[1:5]))
	}
	pos := head
	for {
		if len(b) < pos+2 {
			return nil, 0, fmt.Errorf("数据不够")
		}
		klen := int(binary.BigEndian.Uint16(b[pos:]))
		pos += 2
		if klen == 0 {
			break
		}
		if len(b) < pos+klen {
			return nil, 0, fmt.Errorf("键长度超出剩余数据")
		}
		k := textOrHex(b[pos : pos+klen])
		pos += klen
		v, n, err := decodeValue(b[pos:], depth+1)
		if err != nil {
			return nil, 0, err
		}
		pos += n
		if _, dup := m[k]; !dup {
			m[k] = v
		}
	}
	if len(b) < pos+1 || b[pos] != MarkerObjectEnd {
		return nil, 0, fmt.Errorf("缺少对象结束标记")
	}
	return m, pos + 1, nil
}

// decodeStrict 解严格数组。
func decodeStrict(b []byte, depth int) (any, int, error) {
	if len(b) < 5 {
		return nil, 0, fmt.Errorf("数据不够")
	}
	count := binary.BigEndian.Uint32(b[1:5])
	pos := 5
	out := []any{}
	for i := uint32(0); i < count; i++ {
		v, n, err := decodeValue(b[pos:], depth+1)
		if err != nil {
			return nil, 0, err
		}
		pos += n
		out = append(out, v)
	}
	return out, pos, nil
}

// NestedX 返回嵌套 depth 层容器的字节，格式和上游 test_amf 的 make_nested_container 完全相同：
// 对象和 ECMA 数组每层只有一个键 "x"，最内层的值是 null，严格数组每层只有一个元素。
// kind 取 "object"、"ecma" 或 "strict"。
func NestedX(kind string, depth int) []byte {
	var out []byte
	for range depth {
		switch kind {
		case "object":
			out = append(out, 0x03, 0x00, 0x01, 'x')
		case "ecma":
			out = append(out, 0x08, 0x00, 0x00, 0x00, 0x01, 0x00, 0x01, 'x')
		default:
			out = append(out, 0x0A, 0x00, 0x00, 0x00, 0x01)
		}
	}
	out = append(out, MarkerNull)
	if kind != "strict" {
		for range depth {
			out = append(out, 0x00, 0x00, MarkerObjectEnd)
		}
	}
	return out
}
