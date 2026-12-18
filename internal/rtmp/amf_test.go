package rtmp

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// decodeAll 从 AMF0 开始解码 b 里的全部值，遇到错误就返回已解出的部分和错误。
func decodeAll(b []byte) ([]any, error) {
	d := newAMFDecoder(b, 0)
	var out []any
	for d.remain() > 0 {
		v, err := d.loadValue()
		if err != nil {
			return out, err
		}
		out = append(out, v)
	}
	return out, nil
}

// TestAMFDecodeValues 每一种服务端认识的 AMF0 类型都能解出正确的值；
// 编码用的是独立实现的 rtmpwire，这样编码和解码两边的错误不会互相掩盖。
func TestAMFDecodeValues(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want any
	}{
		{"数字", w.Num(1.5), 1.5},
		{"负数", w.Num(-3), -3.0},
		{"布尔真", w.Bool(true), true},
		{"布尔假", w.Bool(false), false},
		{"字符串", w.Str("abc"), "abc"},
		{"空字符串", w.Str(""), ""},
		{"中文字符串", w.Str("中文"), "中文"},
		{"null", w.Null(), nil},
		{"undefined", w.Undef(), Undefined},
		{"对象", w.Obj(w.P("a", w.Num(1)), w.P("b", w.Str("x"))), Object{"a": 1.0, "b": "x"}},
		{"空对象", w.Obj(), Object{}},
		{"重复的键保留第一个", w.Obj(w.P("a", w.Num(1)), w.P("a", w.Num(2))), Object{"a": 1.0}},
		{"键区分大小写", w.Obj(w.P("a", w.Num(1)), w.P("A", w.Num(2))), Object{"a": 1.0, "A": 2.0}},
		{"ECMA 数组", w.ECMA(w.P("k", w.Bool(true))), ECMAArray{"k": true}},
		{"ECMA 数组个数不符也照解", w.ECMACount(99, w.P("k", w.Null())), ECMAArray{"k": nil}},
		{"严格数组", w.Strict(w.Num(1), w.Str("z")), StrictArray{1.0, "z"}},
		{"空严格数组", w.Strict(), StrictArray{}},
		{"嵌套对象", w.Obj(w.P("o", w.Obj(w.P("n", w.Null())))), Object{"o": Object{"n": nil}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeAll(tc.in)
			if err != nil {
				t.Fatalf("解码失败: %v", err)
			}
			if len(got) != 1 || !reflect.DeepEqual(got[0], tc.want) {
				t.Errorf("得到 %#v，期望 %#v", got, tc.want)
			}
		})
	}
}

// TestAMFDecodeErrors 服务端不认识或不完整的数据一律报错（会话据此断开连接），并且错误能分出原因。
func TestAMFDecodeErrors(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want error
	}{
		{"数字不完整", w.Num(1)[:5], errAMFShort},
		{"布尔缺数据字节", []byte{1}, errAMFShort},
		{"字符串长度字段不完整", []byte{2, 0}, errAMFShort},
		{"字符串内容不完整", []byte{2, 0, 5, 'a'}, errAMFShort},
		{"键不完整", []byte{3, 0, 4, 'a'}, errAMFShort},
		{"对象缺结束标记", []byte{3, 0, 0}, errAMFShort},
		{"对象结束标记不对", []byte{3, 0, 0, 5}, errAMFType},
		{"ECMA 数组缺个数", []byte{8, 0, 0}, errAMFShort},
		{"严格数组缺个数", []byte{10, 0}, errAMFShort},
		{"严格数组元素不够", w.StrictCount(3, w.Num(1)), errAMFShort},
		{"严格数组个数为负一直读到数据耗尽", w.StrictCount(0xFFFFFFFF, w.Num(1)), errAMFShort},
		{"日期不支持", w.Date(1, 0), errAMFUnsupported},
		{"长字符串不支持", w.LongStr("x"), errAMFUnsupported},
		{"引用不支持", w.Ref(0), errAMFUnsupported},
		{"值里出现对象结束标记", []byte{9}, errAMFUnsupported},
		{"对象里的值不支持", w.Cat([]byte{3, 0, 1, 'k'}, w.Date(1, 0)), errAMFUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeAll(tc.in); !errors.Is(err, tc.want) {
				t.Errorf("错误 = %v，期望 %v", err, tc.want)
			}
		})
	}
}

// TestAMFDecodeDepthLimit 容器最多嵌套 64 层：64 层能解，65 层拒绝，三种容器一样。
func TestAMFDecodeDepthLimit(t *testing.T) {
	for _, kind := range []string{"object", "ecma", "strict"} {
		t.Run(kind, func(t *testing.T) {
			if _, err := decodeAll(w.NestedX(kind, maxAMFDepth)); err != nil {
				t.Errorf("%d 层应该能解: %v", maxAMFDepth, err)
			}
			if _, err := decodeAll(w.NestedX(kind, maxAMFDepth+1)); !errors.Is(err, errAMFDepth) {
				t.Errorf("%d 层应该报嵌套超限，实际 %v", maxAMFDepth+1, err)
			}
		})
	}
}

// amf3Decoder 返回已经切换到 AMF3 模式的解码器：先用一个以切换标记开头的字符串触发切换（官方版也是读字符串时碰到 0x11 才切换），
// tail 是切换之后要解码的数据。
func amf3Decoder(t *testing.T, tail []byte) *amfDecoder {
	t.Helper()
	d := newAMFDecoder(w.Cat([]byte{amf0SwitchAMF3}, w.AMF3Str("sw"), tail), 0)
	if s, err := d.loadString(); err != nil || s != "sw" || d.version != 3 {
		t.Fatalf("切换到 AMF3 失败: %q, %v, version=%d", s, err, d.version)
	}
	return d
}

// TestAMF3Values 切换到 AMF3 之后：认识字符串、null、undefined、布尔、整数。
// 整数的 U29 从类型标记字节开始读（官方版的怪癖），所以值恒为 4 且只吃一个字节。
func TestAMF3Values(t *testing.T) {
	cases := []struct {
		name string
		tail []byte
		want any
		used int
	}{
		{"字符串", w.AMF3Str("hi"), "hi", 4},
		{"长字符串用多字节长度", w.AMF3Str(strings.Repeat("a", 200)), strings.Repeat("a", 200), 203},
		{"null", []byte{0x01}, nil, 1},
		{"undefined", []byte{0x00}, Undefined, 1},
		{"假", []byte{0x02}, false, 1},
		{"真", []byte{0x03}, true, 1},
		{"整数恒为四", []byte{0x04, 0x81, 0x01}, 4.0, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := amf3Decoder(t, tc.tail)
			before := d.pos
			got, err := d.loadValue()
			if err != nil || !reflect.DeepEqual(got, tc.want) || d.pos-before != tc.used {
				t.Errorf("得到 %#v, %v，吃掉 %d 字节；期望 %#v，吃掉 %d 字节", got, err, d.pos-before, tc.want, tc.used)
			}
		})
	}
}

// TestAMF3Rejects 切换到 AMF3 之后，数字、对象、数组仍沿用 AMF0 的读法所以读不出来，未知标记报不支持。
func TestAMF3Rejects(t *testing.T) {
	cases := []struct {
		name string
		tail []byte
		want error
	}{
		{"数字标记 5 要求 AMF0 数字标记 0", []byte{0x05, 0, 0, 0, 0, 0, 0, 0, 0}, errAMFType},
		{"对象标记 10", []byte{0x0a}, errAMFType},
		{"数组标记 9", []byte{0x09}, errAMFType},
		{"未知标记", []byte{0x0b}, errAMFUnsupported},
		{"没有数据", nil, errAMFShort},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := amf3Decoder(t, tc.tail).loadValue(); !errors.Is(err, tc.want) {
				t.Errorf("错误 = %v，期望 %v", err, tc.want)
			}
		})
	}
}

// TestAMFLoadU29 U29 前三个字节各带 7 位，第四个字节带满 8 位；数据不够时报错。
func TestAMFLoadU29(t *testing.T) {
	cases := []struct {
		in   []byte
		want uint32
	}{
		{[]byte{0x05}, 5},
		{[]byte{0x81, 0x00}, 128},
		{[]byte{0xff, 0x7f}, 0x3fff},
		{[]byte{0x81, 0x80, 0x00}, 1 << 14},
		{[]byte{0x81, 0x80, 0x80, 0x00}, 1 << 22},
		{[]byte{0xff, 0xff, 0xff, 0xff}, 0x1fffffff},
	}
	for _, tc := range cases {
		d := newAMFDecoder(tc.in, 0)
		got, err := d.loadU29()
		if err != nil || got != tc.want {
			t.Errorf("% x: 得到 %d, %v，期望 %d", tc.in, got, err, tc.want)
		}
	}
	if _, err := newAMFDecoder([]byte{0x81}, 0).loadU29(); !errors.Is(err, errAMFShort) {
		t.Errorf("数据不够应该报 errAMFShort，实际 %v", err)
	}
}

// TestAMFLeadingString 数据消息开头最多跳过两个数字再读字符串；没有数据时返回空串；AMF3 模式下不跳。
func TestAMFLeadingString(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want string
		err  bool
	}{
		{"直接是字符串", w.Str("onMetaData"), "onMetaData", false},
		{"跳过一个数字", w.Cat(w.Num(0), w.Str("x")), "x", false},
		{"跳过两个数字", w.Cat(w.Num(0), w.Num(1), w.Str("x")), "x", false},
		{"三个数字只跳两个，第三个当字符串读失败", w.Cat(w.Num(0), w.Num(1), w.Num(2), w.Str("x")), "", true},
		{"没有数据", nil, "", false},
		{"只有数字", w.Num(0), "", false},
		{"数字不完整", w.Num(0)[:4], "", true},
		{"开头不是字符串", w.Bool(true), "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := newAMFDecoder(tc.in, 0).loadLeadingString()
			if (err != nil) != tc.err || got != tc.want {
				t.Errorf("得到 %q, %v，期望 %q, 出错=%v", got, err, tc.want, tc.err)
			}
		})
	}
	d := newAMFDecoder(w.Cat([]byte{0x11}, w.Num(0), w.AMF3Str("x")), 0)
	d.pos, d.version = 1, 3
	if _, err := d.loadLeadingString(); err == nil {
		t.Error("AMF3 模式下不跳过数字，应该因类型不符失败")
	}
}

// TestAMFAccessors 取值辅助函数：数字和布尔互通，整数按 C 的方式截断，非有限数报错之外返回 0。
func TestAMFAccessors(t *testing.T) {
	if s, err := asString("a"); err != nil || s != "a" {
		t.Errorf("asString = %q, %v", s, err)
	}
	if _, err := asString(1.0); !errors.Is(err, errAMFType) {
		t.Errorf("asString(数字) 应该报类型错误: %v", err)
	}
	for in, want := range map[any]float64{2.5: 2.5, true: 1, false: 0} {
		if got, err := asNumber(in); err != nil || got != want {
			t.Errorf("asNumber(%v) = %v, %v", in, got, err)
		}
	}
	if _, err := asNumber("1"); !errors.Is(err, errAMFType) {
		t.Errorf("asNumber(字符串) 应该报类型错误: %v", err)
	}
	for in, want := range map[any]int{2.9: 2, -2.9: -2, true: 1, math.NaN(): 0, math.Inf(1): 0} {
		if got, err := asInteger(in); err != nil || got != want {
			t.Errorf("asInteger(%v) = %v, %v", in, got, err)
		}
	}
	if _, err := asInteger(nil); err == nil {
		t.Error("asInteger(null) 应该报错")
	}
	for _, v := range []any{Object{"k": 1.0}, ECMAArray{"k": 1.0}} {
		if got, err := field(v, "k"); err != nil || got != 1.0 {
			t.Errorf("field(%T) = %v, %v", v, got, err)
		}
		if got, err := field(v, "missing"); err != nil || got != nil {
			t.Errorf("缺少的键应该是 null: %v, %v", got, err)
		}
	}
	if _, err := field("str", "k"); !errors.Is(err, errAMFType) {
		t.Errorf("field(字符串) 应该报类型错误: %v", err)
	}
}

// TestAMFEncode 编码规则：键按字节序排序，空字符串编成 null，ECMA 数组带个数，整数按数字编码，未知类型编成 null。
func TestAMFEncode(t *testing.T) {
	got := new(amfEncoder).encode("onMetaData", ECMAArray{"b": 2, "a": "", "c": true}).bytes()
	want := w.Cat(w.Str("onMetaData"),
		w.ECMA(w.P("a", w.Null()), w.P("b", w.Num(2)), w.P("c", w.Bool(true))))
	if !reflect.DeepEqual(got, want) {
		t.Errorf("编码结果不对:\n得到 % x\n期望 % x", got, want)
	}
	all := new(amfEncoder).encode(nil, Undefined, 1.5, Object{"k": StrictArray{1.0}}, struct{}{}).bytes()
	wantAll := w.Cat(w.Null(), w.Undef(), w.Num(1.5), w.Obj(w.P("k", w.Strict(w.Num(1)))), w.Null())
	if !reflect.DeepEqual(all, wantAll) {
		t.Errorf("混合编码不对:\n得到 % x\n期望 % x", all, wantAll)
	}
}

// TestAMFEncodeLongStringTruncates 超过 65535 字节的字符串和键被截断到能表示的最大长度，而不是写出错误的长度字段。
func TestAMFEncodeLongStringTruncates(t *testing.T) {
	long := strings.Repeat("a", maxAMFString+10)
	got := new(amfEncoder).encode(long).bytes()
	if len(got) != 1+2+maxAMFString || got[1] != 0xff || got[2] != 0xff {
		t.Errorf("字符串应截断到 %d 字节，实际总长 %d", maxAMFString, len(got))
	}
	gotKey := new(amfEncoder).encode(Object{long: 1.0}).bytes()
	if gotKey[1] != 0xff || gotKey[2] != 0xff {
		t.Errorf("键长度字段 = % x", gotKey[1:3])
	}
}

// TestAMFRoundTrip 编码再解码得到原来的值（空字符串除外：它会变成 null）。
func TestAMFRoundTrip(t *testing.T) {
	in := []any{"cmd", 3.0, Object{"a": "x", "n": Object{"b": false}}, ECMAArray{"k": 1.0}, StrictArray{"s", nil}, true, nil}
	got, err := decodeAll(new(amfEncoder).encode(in...).bytes())
	if err != nil || !reflect.DeepEqual(got, in) {
		t.Errorf("往返不一致: %#v, %v", got, err)
	}
}
