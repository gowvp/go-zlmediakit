// Package jsonx 提供与官方版 JSON 输出字节一致的写出函数，以及请求体的解析函数。
//
// 官方版所有 HTTP 响应和 Hook 请求体都走 jsoncpp 的 toStyledString()：
// 键按字节序、制表符缩进、冒号前后各一个空格、非空数组一律多行、
// 非 ASCII 字符转成 \uXXXX、末尾带换行。本包只实现这套输出风格。
package jsonx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
)

const (
	// indentUnit 是每一层缩进的字符，官方版用制表符。
	indentUnit = '\t'
	// floatPrecision 是实数输出的有效数字位数，官方版默认 17 位。
	floatPrecision = 17
	// hexDigits 用于把码点写成小写十六进制。
	hexDigits = "0123456789abcdef"
	// replacementChar 是非法 UTF-8 序列对应的码点（U+FFFD）。
	replacementChar = 0xFFFD
)

// encoder 保存一次写出过程中的输出缓冲。
type encoder struct {
	buf bytes.Buffer
}

// Marshal 把 v 按官方版 toStyledString() 的风格写成 JSON 文本（含末尾换行）。
// v 支持 nil、bool、各种整数与浮点、string、json.Number、[]any、map[string]any，
// 以及任意以 string 为键的 map、任意切片或数组、指针与接口；其余类型返回错误。
func Marshal(v any) ([]byte, error) {
	var e encoder
	if err := e.encode(v, 0, false); err != nil {
		return nil, err
	}
	e.buf.WriteByte('\n')
	return e.buf.Bytes(), nil
}

// newline 写出换行和 level 层缩进。
func (e *encoder) newline(level int) {
	e.buf.WriteByte('\n')
	for range level {
		e.buf.WriteByte(indentUnit)
	}
}

// encode 写出一个值。level 是这个值所在位置的缩进层数；
// breakFirst 为真表示这是对象成员的值，非空容器要先换行再写开括号（官方版 "key" : 后面带空格直接换行）。
func (e *encoder) encode(v any, level int, breakFirst bool) error {
	switch x := v.(type) {
	case nil:
		e.buf.WriteString("null")
	case bool:
		e.buf.WriteString(strconv.FormatBool(x))
	case string:
		e.quote(x)
	case json.Number:
		return e.encodeNumber(x)
	case int, int8, int16, int32, int64:
		e.buf.WriteString(strconv.FormatInt(reflect.ValueOf(x).Int(), 10))
	case uint, uint8, uint16, uint32, uint64, uintptr:
		e.buf.WriteString(strconv.FormatUint(reflect.ValueOf(x).Uint(), 10))
	case float32:
		e.float(float64(x))
	case float64:
		e.float(x)
	case map[string]any:
		return e.object(len(x), slices.Sorted(maps.Keys(x)), func(k string) any { return x[k] }, level, breakFirst)
	case []any:
		return e.array(len(x), func(i int) any { return x[i] }, level, breakFirst)
	default:
		return e.encodeReflect(reflect.ValueOf(v), level, breakFirst)
	}
	return nil
}

// encodeNumber 写出 json.Number：整数按整数写，其余按实数写，保证和官方版对同一个数的输出一致。
func (e *encoder) encodeNumber(n json.Number) error {
	if i, err := strconv.ParseInt(string(n), 10, 64); err == nil {
		e.buf.WriteString(strconv.FormatInt(i, 10))
		return nil
	}
	if u, err := strconv.ParseUint(string(n), 10, 64); err == nil {
		e.buf.WriteString(strconv.FormatUint(u, 10))
		return nil
	}
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil && !math.IsInf(f, 0) {
		return fmt.Errorf("jsonx: 非法数字 %q: %w", string(n), err)
	}
	e.float(f)
	return nil
}

// encodeReflect 处理常见类型之外的值：指针、接口、string 键的 map、切片和数组。
func (e *encoder) encodeReflect(rv reflect.Value, level int, breakFirst bool) error {
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface:
		if rv.IsNil() {
			e.buf.WriteString("null")
			return nil
		}
		return e.encode(rv.Elem().Interface(), level, breakFirst)
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return fmt.Errorf("jsonx: 不支持键类型 %s 的 map", rv.Type().Key())
		}
		return e.reflectMap(rv, level, breakFirst)
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			e.buf.WriteString("[]")
			return nil
		}
		return e.array(rv.Len(), func(i int) any { return rv.Index(i).Interface() }, level, breakFirst)
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return e.encode(reflectScalar(rv), level, breakFirst)
	}
	return fmt.Errorf("jsonx: 不支持的类型 %s", rv.Type())
}

// reflectScalar 把自定义命名的基础类型（如 type Code int）转成对应的内置类型。
func reflectScalar(rv reflect.Value) any {
	switch rv.Kind() {
	case reflect.Bool:
		return rv.Bool()
	case reflect.String:
		return rv.String()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return rv.Uint()
	default:
		return rv.Float()
	}
}

// reflectMap 写出任意 string 键的 map。
func (e *encoder) reflectMap(rv reflect.Value, level int, breakFirst bool) error {
	keys := make([]string, 0, rv.Len())
	byKey := make(map[string]reflect.Value, rv.Len())
	for it := rv.MapRange(); it.Next(); {
		k := it.Key().String()
		keys = append(keys, k)
		byKey[k] = it.Value()
	}
	slices.Sort(keys)
	return e.object(len(keys), keys, func(k string) any { return byKey[k].Interface() }, level, breakFirst)
}

// object 写出对象。keys 已按字节序排好；空对象直接写 {}。
func (e *encoder) object(n int, keys []string, get func(string) any, level int, breakFirst bool) error {
	if n == 0 {
		e.buf.WriteString("{}")
		return nil
	}
	if breakFirst {
		e.newline(level)
	}
	e.buf.WriteByte('{')
	for i, k := range keys {
		e.newline(level + 1)
		e.quote(k)
		e.buf.WriteString(" : ")
		if err := e.encode(get(k), level+1, true); err != nil {
			return err
		}
		if i < len(keys)-1 {
			e.buf.WriteByte(',')
		}
	}
	e.newline(level)
	e.buf.WriteByte('}')
	return nil
}

// array 写出数组。官方版默认设置下非空数组一律多行；空数组直接写 []。
func (e *encoder) array(n int, get func(int) any, level int, breakFirst bool) error {
	if n == 0 {
		e.buf.WriteString("[]")
		return nil
	}
	if breakFirst {
		e.newline(level)
	}
	e.buf.WriteByte('[')
	for i := range n {
		e.newline(level + 1)
		if err := e.encode(get(i), level+1, false); err != nil {
			return err
		}
		if i < n-1 {
			e.buf.WriteByte(',')
		}
	}
	e.newline(level)
	e.buf.WriteByte(']')
	return nil
}

// float 按官方版规则写实数：%.17g，既无小数点也无指数时补 ".0"；
// NaN 写 null，正负无穷写 ±1e+9999。
func (e *encoder) float(f float64) {
	switch {
	case math.IsNaN(f):
		e.buf.WriteString("null")
		return
	case math.IsInf(f, 1):
		e.buf.WriteString("1e+9999")
		return
	case math.IsInf(f, -1):
		e.buf.WriteString("-1e+9999")
		return
	}
	s := strconv.FormatFloat(f, 'g', floatPrecision, 64)
	e.buf.WriteString(s)
	if !bytes.ContainsAny([]byte(s), ".e") {
		e.buf.WriteString(".0")
	}
}

// quote 写出带引号的字符串：常见控制字符用短转义，其余控制字符和所有非 ASCII 字符写成 \uXXXX，
// 超出 BMP 的码点写成代理对，非法 UTF-8 的处理与官方版逐字节一致。
func (e *encoder) quote(s string) {
	e.buf.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if short, ok := shortEscape(c); ok {
			e.buf.WriteString(short)
			continue
		}
		cp, extra := utf8ToCodepoint(s, i)
		i += extra
		switch {
		case cp < 0x20:
			e.hex16(cp)
		case cp < 0x80:
			e.buf.WriteByte(byte(cp))
		case cp < 0x10000:
			e.hex16(cp)
		default:
			cp -= 0x10000
			e.hex16(0xd800 + (cp>>10)&0x3ff)
			e.hex16(0xdc00 + cp&0x3ff)
		}
	}
	e.buf.WriteByte('"')
}

// shortEscape 返回需要用反斜杠短转义的字符对应的文本。
func shortEscape(c byte) (string, bool) {
	switch c {
	case '"':
		return `\"`, true
	case '\\':
		return `\\`, true
	case '\b':
		return `\b`, true
	case '\f':
		return `\f`, true
	case '\n':
		return `\n`, true
	case '\r':
		return `\r`, true
	case '\t':
		return `\t`, true
	}
	return "", false
}

// hex16 写出 \uXXXX（小写十六进制）。
func (e *encoder) hex16(x uint32) {
	e.buf.WriteString(`\u`)
	e.buf.WriteByte(hexDigits[(x>>12)&0xf])
	e.buf.WriteByte(hexDigits[(x>>8)&0xf])
	e.buf.WriteByte(hexDigits[(x>>4)&0xf])
	e.buf.WriteByte(hexDigits[x&0xf])
}

// utf8ToCodepoint 解出 s[i] 起的一个码点，返回码点和额外吃掉的字节数。
// 官方版不校验后续字节是否是 10xxxxxx，只在剩余字节不足、过长编码、代理区码点时返回 U+FFFD，
// 这里原样复刻，保证非法输入下输出也一致。
func utf8ToCodepoint(s string, i int) (uint32, int) {
	first := uint32(s[i])
	remain := len(s) - i
	switch {
	case first < 0x80:
		return first, 0
	case first < 0xE0:
		if remain < 2 {
			return replacementChar, 0
		}
		cp := (first&0x1F)<<6 | uint32(s[i+1])&0x3F
		if cp < 0x80 {
			return replacementChar, 1
		}
		return cp, 1
	case first < 0xF0:
		if remain < 3 {
			return replacementChar, 0
		}
		cp := (first&0x0F)<<12 | (uint32(s[i+1])&0x3F)<<6 | uint32(s[i+2])&0x3F
		if (cp >= 0xD800 && cp <= 0xDFFF) || cp < 0x800 {
			return replacementChar, 2
		}
		return cp, 2
	case first < 0xF8:
		if remain < 4 {
			return replacementChar, 0
		}
		cp := (first&0x07)<<18 | (uint32(s[i+1])&0x3F)<<12 | (uint32(s[i+2])&0x3F)<<6 | uint32(s[i+3])&0x3F
		if cp < 0x10000 {
			return replacementChar, 3
		}
		return cp, 3
	}
	return replacementChar, 0
}
