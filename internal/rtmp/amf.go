package rtmp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
)

// AMF0 类型标记，来自 Adobe 的 AMF0 规范。
const (
	amf0Number      = 0
	amf0Boolean     = 1
	amf0String      = 2
	amf0Object      = 3
	amf0Null        = 5
	amf0Undefined   = 6
	amf0ECMAArray   = 8
	amf0ObjectEnd   = 9
	amf0StrictArray = 10
	amf0SwitchAMF3  = 17
)

// AMF3 类型标记。服务端只在 AMF0 数据里通过切换标记进入 AMF3，且只认识这几种。
const (
	amf3Undefined = 0
	amf3Null      = 1
	amf3False     = 2
	amf3True      = 3
	amf3Integer   = 4
	amf3Number    = 5
	amf3String    = 6
	amf3Array     = 9
	amf3Object    = 10
)

const (
	// maxAMFDepth 是容器（对象、ECMA 数组、严格数组）允许的最大嵌套层数，超过就拒绝解码。
	maxAMFDepth = 64

	// maxAMFString 是 AMF0 短字符串和对象键能表示的最大字节数（2 字节长度）。
	maxAMFString = 0xFFFF

	// leadingNumberLimit 是数据消息开头最多跳过的数字个数：个别推流器会在 onMetaData 前多发两个数字。
	leadingNumberLimit = 2

	// u29Bytes 是 AMF3 的 U29 变长整数最多占用的字节数。
	u29Bytes = 4
)

// 解码失败的几类原因。只用于日志和错误判断：服务端遇到任何一种都会断开连接。
var (
	// errAMFShort 表示数据不够。
	errAMFShort = errors.New("amf: 数据不足")

	// errAMFType 表示类型标记不是期望的那种。
	errAMFType = errors.New("amf: 类型不符")

	// errAMFDepth 表示嵌套超过 maxAMFDepth 层。
	errAMFDepth = errors.New("amf: 嵌套层数超限")

	// errAMFUnsupported 表示遇到服务端不支持的类型。
	errAMFUnsupported = errors.New("amf: 不支持的类型")
)

// undefinedValue 是 AMF 的 undefined 值的类型。
type undefinedValue struct{}

// Undefined 是 AMF 的 undefined 值。
var Undefined any = undefinedValue{}

// Object 是 AMF 对象：键值对集合。编码时键按字节序排序，解码时重复的键保留第一个。
type Object map[string]any

// ECMAArray 是 ECMA 数组：和对象一样的键值对集合，编码时额外带上元素个数。
type ECMAArray map[string]any

// StrictArray 是严格数组：按顺序排列的值。
type StrictArray []any

// amfDecoder 是 AMF 解码器，一次解码一段字节。version 为 0 表示 AMF0，遇到切换标记后变成 3。
type amfDecoder struct {
	buf     []byte
	pos     int
	version int
	depth   int
}

// newAMFDecoder 创建从 pos 开始解码 buf 的 AMF0 解码器。
func newAMFDecoder(buf []byte, pos int) *amfDecoder {
	return &amfDecoder{buf: buf, pos: pos}
}

// remain 返回还没解码的字节数。
func (d *amfDecoder) remain() int { return max(len(d.buf)-d.pos, 0) }

// front 看下一个字节但不前进。
func (d *amfDecoder) front() (byte, error) {
	if d.pos >= len(d.buf) {
		return 0, errAMFShort
	}
	return d.buf[d.pos], nil
}

// popFront 取下一个字节并前进。AMF0 模式下碰到切换到 AMF3 的标记会先吃掉它、改成 AMF3 模式，再取后面的字节：
// 这是官方版的解码行为，连布尔值的数据字节也会被这样处理，所以照旧。
func (d *amfDecoder) popFront() (byte, error) {
	b, err := d.front()
	if err != nil {
		return 0, err
	}
	if d.version == 0 && b == amf0SwitchAMF3 {
		d.pos++
		d.version = 3
	}
	if d.pos >= len(d.buf) {
		return 0, errAMFShort
	}
	b = d.buf[d.pos]
	d.pos++
	return b, nil
}

// loadNumber 解一个 AMF0 数字（标记必须是 0），AMF3 模式下同样要求标记 0。
func (d *amfDecoder) loadNumber() (float64, error) {
	m, err := d.popFront()
	if err != nil {
		return 0, err
	}
	if m != amf0Number {
		return 0, fmt.Errorf("%w: 期望数字", errAMFType)
	}
	if d.pos+8 > len(d.buf) {
		return 0, errAMFShort
	}
	v := math.Float64frombits(binary.BigEndian.Uint64(d.buf[d.pos:]))
	d.pos += 8
	return v, nil
}

// loadBool 解一个布尔值：标记 1 加一个数据字节，非 0 为真。
func (d *amfDecoder) loadBool() (bool, error) {
	m, err := d.popFront()
	if err != nil {
		return false, err
	}
	if m != amf0Boolean {
		return false, fmt.Errorf("%w: 期望布尔值", errAMFType)
	}
	b, err := d.popFront()
	return b != 0, err
}

// loadU29 解 AMF3 的变长整数：前三个字节各带 7 位，第四个字节带满 8 位。
// 注意它从当前位置开始读，类型标记字节本身也会被当成第一个字节，这是官方版的做法。
func (d *amfDecoder) loadU29() (uint32, error) {
	var v uint32
	for i := range u29Bytes {
		b, err := d.popFront()
		if err != nil {
			return 0, err
		}
		if i == u29Bytes-1 {
			return v<<8 | uint32(b), nil
		}
		v = v<<7 | uint32(b&0x7f)
		if b&0x80 == 0 {
			break
		}
	}
	return v, nil
}

// loadString 解一个字符串：AMF0 用 2 字节长度，AMF3 用 U29 长度（右移一位）。
func (d *amfDecoder) loadString() (string, error) {
	m, err := d.popFront()
	if err != nil {
		return "", err
	}
	var n int
	if d.version == 3 {
		if m != amf3String {
			return "", fmt.Errorf("%w: 期望字符串", errAMFType)
		}
		u, err := d.loadU29()
		if err != nil {
			return "", err
		}
		n = int(u / 2)
	} else {
		if m != amf0String {
			return "", fmt.Errorf("%w: 期望字符串", errAMFType)
		}
		if d.pos+2 > len(d.buf) {
			return "", errAMFShort
		}
		n = int(binary.BigEndian.Uint16(d.buf[d.pos:]))
		d.pos += 2
	}
	if d.pos+n > len(d.buf) {
		return "", errAMFShort
	}
	s := string(d.buf[d.pos : d.pos+n])
	d.pos += n
	return s, nil
}

// loadValue 解一个任意值。AMF0 认识数字、布尔、字符串、对象、ECMA 数组、null、undefined、严格数组；
// AMF3 认识字符串、数字（标记 5，但数据仍按 AMF0 数字读）、整数、布尔、对象、数组、null、undefined。
func (d *amfDecoder) loadValue() (any, error) {
	t, err := d.front()
	if err != nil {
		return nil, err
	}
	if d.version == 3 {
		return d.loadAMF3Value(t)
	}
	switch t {
	case amf0String:
		return d.loadString()
	case amf0Number:
		return d.loadNumber()
	case amf0Boolean:
		return d.loadBool()
	case amf0Object:
		return d.loadObject()
	case amf0ECMAArray:
		return d.loadECMA()
	case amf0Null:
		d.pos++
		return nil, nil
	case amf0Undefined:
		d.pos++
		return Undefined, nil
	case amf0StrictArray:
		return d.loadStrictArray()
	}
	return nil, fmt.Errorf("%w: AMF0 类型 %d", errAMFUnsupported, t)
}

// loadAMF3Value 解 AMF3 模式下标记为 t 的值。
// 注意 AMF3 的整数、对象、数组沿用了 AMF0 的读取函数，所以这几种实际能不能解出来取决于数据，照官方版的行为处理。
func (d *amfDecoder) loadAMF3Value(t byte) (any, error) {
	switch t {
	case amf3String:
		return d.loadString()
	case amf3Number:
		return d.loadNumber()
	case amf3Integer:
		u, err := d.loadU29()
		return float64(int32(u)), err
	case amf3False, amf3True:
		d.pos++
		return t == amf3True, nil
	case amf3Object:
		return d.loadObject()
	case amf3Array:
		return d.loadECMA()
	case amf3Null:
		d.pos++
		return nil, nil
	case amf3Undefined:
		d.pos++
		return Undefined, nil
	}
	return nil, fmt.Errorf("%w: AMF3 类型 %d", errAMFUnsupported, t)
}

// loadKey 解对象的键：2 字节长度加内容，没有类型标记。
func (d *amfDecoder) loadKey() (string, error) {
	if d.pos+2 > len(d.buf) {
		return "", errAMFShort
	}
	n := int(binary.BigEndian.Uint16(d.buf[d.pos:]))
	d.pos += 2
	if d.pos+n > len(d.buf) {
		return "", errAMFShort
	}
	s := string(d.buf[d.pos : d.pos+n])
	d.pos += n
	return s, nil
}

// enter 进入一层容器，超过最大嵌套层数就报错；返回的函数用来退出这一层。
func (d *amfDecoder) enter() (func(), error) {
	if d.depth >= maxAMFDepth {
		return nil, errAMFDepth
	}
	d.depth++
	return func() { d.depth-- }, nil
}

// loadPairs 读键值对直到遇到空键，再检查对象结束标记；重复的键保留第一个。
func (d *amfDecoder) loadPairs() (map[string]any, error) {
	out := map[string]any{}
	for {
		k, err := d.loadKey()
		if err != nil {
			return nil, err
		}
		if k == "" {
			break
		}
		v, err := d.loadValue()
		if err != nil {
			return nil, err
		}
		if _, dup := out[k]; !dup {
			out[k] = v
		}
	}
	m, err := d.popFront()
	if err != nil {
		return nil, err
	}
	if m != amf0ObjectEnd {
		return nil, fmt.Errorf("%w: 期望对象结束标记", errAMFType)
	}
	return out, nil
}

// loadObject 解一个对象。
func (d *amfDecoder) loadObject() (any, error) {
	leave, err := d.enter()
	if err != nil {
		return nil, err
	}
	defer leave()
	m, err := d.popFront()
	if err != nil {
		return nil, err
	}
	if m != amf0Object {
		return nil, fmt.Errorf("%w: 期望对象", errAMFType)
	}
	pairs, err := d.loadPairs()
	return Object(pairs), err
}

// loadECMA 解一个 ECMA 数组：4 字节元素个数被忽略，后面和对象一样。
func (d *amfDecoder) loadECMA() (any, error) {
	leave, err := d.enter()
	if err != nil {
		return nil, err
	}
	defer leave()
	m, err := d.popFront()
	if err != nil {
		return nil, err
	}
	if m != amf0ECMAArray {
		return nil, fmt.Errorf("%w: 期望 ECMA 数组", errAMFType)
	}
	if d.pos+4 > len(d.buf) {
		return nil, errAMFShort
	}
	d.pos += 4
	pairs, err := d.loadPairs()
	return ECMAArray(pairs), err
}

// loadStrictArray 解一个严格数组：4 字节有符号元素个数加那么多个值，没有结束标记。
// 个数是负数时循环会一直读到数据耗尽，必然以数据不足失败，和官方版一致。
func (d *amfDecoder) loadStrictArray() (any, error) {
	leave, err := d.enter()
	if err != nil {
		return nil, err
	}
	defer leave()
	m, err := d.popFront()
	if err != nil {
		return nil, err
	}
	if m != amf0StrictArray {
		return nil, fmt.Errorf("%w: 期望严格数组", errAMFType)
	}
	if d.pos+4 > len(d.buf) {
		return nil, errAMFShort
	}
	n := int32(binary.BigEndian.Uint32(d.buf[d.pos:]))
	d.pos += 4
	out := StrictArray{}
	for ; n != 0; n-- {
		v, err := d.loadValue()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// loadLeadingString 读数据消息开头的字符串：最多跳过两个前导数字，没有剩余数据时返回空串。
func (d *amfDecoder) loadLeadingString() (string, error) {
	for range leadingNumberLimit {
		t, err := d.front()
		if d.remain() == 0 || d.version != 0 || err != nil || t != amf0Number {
			break
		}
		if _, err := d.loadNumber(); err != nil {
			return "", err
		}
	}
	if d.remain() == 0 {
		return "", nil
	}
	return d.loadString()
}

// asString 取字符串值，不是字符串就报错。
func asString(v any) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%w: 不是字符串", errAMFType)
	}
	return s, nil
}

// asNumber 把数字或布尔值转成数字，其余类型报错。
func asNumber(v any) (float64, error) {
	switch x := v.(type) {
	case float64:
		return x, nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	}
	return 0, fmt.Errorf("%w: 不是数字", errAMFType)
}

// asInteger 把数字或布尔值转成整数（数字按 C 的方式截断），其余类型报错。
func asInteger(v any) (int, error) {
	n, err := asNumber(v)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, err
	}
	return int(n), nil
}

// field 取对象或 ECMA 数组里某个键的值；键不存在返回 nil（null），值不是对象或 ECMA 数组就报错。
func field(v any, key string) (any, error) {
	switch x := v.(type) {
	case Object:
		return x[key], nil
	case ECMAArray:
		return x[key], nil
	}
	return nil, fmt.Errorf("%w: 不是对象", errAMFType)
}

// amfEncoder 把值编码成 AMF0。
type amfEncoder struct{ buf []byte }

// encode 依次编码多个值。
func (e *amfEncoder) encode(vs ...any) *amfEncoder {
	for _, v := range vs {
		e.value(v)
	}
	return e
}

// bytes 返回已经编码的字节。
func (e *amfEncoder) bytes() []byte { return e.buf }

// key 写对象的键：2 字节长度加内容，超过 65535 字节的部分截断。
func (e *amfEncoder) key(s string) {
	s = s[:min(len(s), maxAMFString)]
	e.buf = binary.BigEndian.AppendUint16(e.buf, uint16(len(s)))
	e.buf = append(e.buf, s...)
}

// pairs 按键的字节序写一组键值对和结束标记；ecmaCount 为 true 时先写元素个数。
func (e *amfEncoder) pairs(m map[string]any, marker byte, ecmaCount bool) {
	e.buf = append(e.buf, marker)
	if ecmaCount {
		e.buf = binary.BigEndian.AppendUint32(e.buf, uint32(len(m)))
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		e.key(k)
		e.value(m[k])
	}
	e.key("")
	e.buf = append(e.buf, amf0ObjectEnd)
}

// value 编码一个值：空字符串按官方版的做法编成 null，整数按数字编码。
func (e *amfEncoder) value(v any) {
	switch x := v.(type) {
	case nil:
		e.buf = append(e.buf, amf0Null)
	case undefinedValue:
		e.buf = append(e.buf, amf0Undefined)
	case string:
		e.str(x)
	case float64:
		e.number(x)
	case int:
		e.number(float64(x))
	case bool:
		e.buf = append(e.buf, amf0Boolean, boolByte(x))
	case Object:
		e.pairs(x, amf0Object, false)
	case ECMAArray:
		e.pairs(x, amf0ECMAArray, true)
	case StrictArray:
		e.buf = append(e.buf, amf0StrictArray)
		e.buf = binary.BigEndian.AppendUint32(e.buf, uint32(len(x)))
		for _, item := range x {
			e.value(item)
		}
	default:
		e.buf = append(e.buf, amf0Null)
	}
}

// str 编码字符串：空串编成 null，超过 65535 字节的部分截断。
func (e *amfEncoder) str(s string) {
	if s == "" {
		e.buf = append(e.buf, amf0Null)
		return
	}
	s = s[:min(len(s), maxAMFString)]
	e.buf = append(e.buf, amf0String)
	e.buf = binary.BigEndian.AppendUint16(e.buf, uint16(len(s)))
	e.buf = append(e.buf, s...)
}

// number 编码数字。
func (e *amfEncoder) number(f float64) {
	e.buf = append(e.buf, amf0Number)
	e.buf = binary.BigEndian.AppendUint64(e.buf, math.Float64bits(f))
}

// boolByte 把布尔值转成 0 或 1。
func boolByte(b bool) byte {
	if b {
		return 1
	}
	return 0
}
