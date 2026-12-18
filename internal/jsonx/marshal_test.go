package jsonx

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// replayInput 是金样里 input 的统一描述（见 tools/probes/jsoncpp/jsoncpp_test.go 开头的说明）。
type replayInput struct {
	T        string          `json:"t"`
	V        bool            `json:"v"`
	I64      string          `json:"i64"`
	U64      string          `json:"u64"`
	BitsHex  string          `json:"bits_hex"`
	Hex      string          `json:"hex"`
	Repeat   *repeatSpec     `json:"repeat"`
	Items    []replayInput   `json:"items"`
	Members  []replayMember  `json:"members"`
	Value    *replayInput    `json:"value"`
	Comments json.RawMessage `json:"comments"`
}

// repeatSpec 描述「把一段字节重复 count 次」的大字符串。
type repeatSpec struct {
	Count     int    `json:"count"`
	RepeatHex string `json:"repeat_hex"`
}

// replayMember 是对象的一个成员。
type replayMember struct {
	KeyHex string      `json:"key_hex"`
	Value  replayInput `json:"value"`
}

// hasComments 判断输入树里是否带注释（本包不实现 Value 的注释，这类用例不重放）。
func (in replayInput) hasComments() bool {
	if len(in.Comments) > 0 {
		return true
	}
	if in.Value != nil && in.Value.hasComments() {
		return true
	}
	for _, it := range in.Items {
		if it.hasComments() {
			return true
		}
	}
	for _, m := range in.Members {
		if m.Value.hasComments() {
			return true
		}
	}
	return false
}

// build 把金样输入描述还原成 Marshal 的入参。
func (in replayInput) build(t *testing.T) any {
	t.Helper()
	if in.Value != nil {
		return in.Value.build(t)
	}
	switch in.T {
	case "null":
		return nil
	case "bool":
		return in.V
	case "int":
		n, err := strconv.ParseInt(in.I64, 10, 64)
		mustNoErr(t, err)
		return n
	case "uint":
		n, err := strconv.ParseUint(in.U64, 10, 64)
		mustNoErr(t, err)
		return n
	case "real":
		bits, err := strconv.ParseUint(in.BitsHex, 16, 64)
		mustNoErr(t, err)
		return math.Float64frombits(bits)
	case "string":
		return in.buildString(t)
	case "array", "object":
		return in.buildContainer(t)
	}
	t.Fatalf("未知输入类型 %q", in.T)
	return nil
}

// buildContainer 还原数组或对象输入。
func (in replayInput) buildContainer(t *testing.T) any {
	t.Helper()
	if in.T == "array" {
		arr := make([]any, 0, len(in.Items))
		for _, it := range in.Items {
			arr = append(arr, it.build(t))
		}
		return arr
	}
	obj := make(map[string]any, len(in.Members))
	for _, m := range in.Members {
		k, err := golden.Hex(m.KeyHex)
		mustNoErr(t, err)
		obj[string(k)] = m.Value.build(t)
	}
	return obj
}

// buildString 还原字符串输入（可能是十六进制字节，也可能是重复串）。
func (in replayInput) buildString(t *testing.T) string {
	t.Helper()
	if in.Repeat != nil {
		unit, err := golden.Hex(in.Repeat.RepeatHex)
		mustNoErr(t, err)
		return strings.Repeat(string(unit), in.Repeat.Count)
	}
	b, err := golden.Hex(in.Hex)
	mustNoErr(t, err)
	return string(b)
}

// mustNoErr 遇到错误立即终止当前测试。
func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// checkStyled 比较输出与金样期望：期望可能是整串，也可能是大数据摘要 {length, sha256_hex}。
func checkStyled(t *testing.T, got []byte, want json.RawMessage) {
	t.Helper()
	var s string
	if err := json.Unmarshal(want, &s); err == nil {
		if string(got) != s {
			t.Fatalf("输出不一致\n got: %q\nwant: %q", got, s)
		}
		return
	}
	var d struct {
		Length int    `json:"length"`
		Sha    string `json:"sha256_hex"`
	}
	mustNoErr(t, json.Unmarshal(want, &d))
	sum := sha256.Sum256(got)
	if len(got) != d.Length || hex.EncodeToString(sum[:]) != d.Sha {
		t.Fatalf("摘要不一致: length=%d want %d, sha=%x want %s", len(got), d.Length, sum, d.Sha)
	}
}

// TestMarshalGoldenWrite 把官方版 jsoncpp 写出金样逐条喂给 Marshal，字节必须完全一致。
// 带注释的用例（comment_*、array_elem_comment）不重放：官方版注释只会出现在
// 被解析过的带注释文档里，响应和 Hook 请求体不会产生注释，Go 版不实现注释。
func TestMarshalGoldenWrite(t *testing.T) {
	var g struct {
		Probe    string `json:"probe"`
		Upstream string `json:"upstream"`
		Cases    []struct {
			Name   string          `json:"name"`
			Input  replayInput     `json:"input"`
			Expect json.RawMessage `json:"expect"`
		} `json:"cases"`
	}
	mustNoErr(t, golden.Load("jsoncpp_write", &g))
	replayed := 0
	for _, c := range g.Cases {
		if c.Input.hasComments() {
			continue
		}
		replayed++
		t.Run(c.Name, func(t *testing.T) {
			var exp struct {
				Styled json.RawMessage `json:"styled"`
			}
			mustNoErr(t, json.Unmarshal(c.Expect, &exp))
			got, err := Marshal(c.Input.build(t))
			mustNoErr(t, err)
			checkStyled(t, got, exp.Styled)
		})
	}
	if replayed < 170 {
		t.Fatalf("重放的用例只有 %d 条，应不少于 170 条", replayed)
	}
}

// TestMarshalRealResponseShapes 覆盖响应里真实出现的结构：嵌套、中文、emoji、长整数、负数。
func TestMarshalRealResponseShapes(t *testing.T) {
	for _, c := range realResponseShapes() {
		t.Run(c.name, func(t *testing.T) {
			got, err := Marshal(c.in)
			mustNoErr(t, err)
			if string(got) != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// shapeCase 是一条「输入值 → 期望文本」的用例。
type shapeCase struct {
	name string
	in   any
	want string
}

// realResponseShapes 返回响应和 Hook 里真实出现的结构及其期望输出。
func realResponseShapes() []shapeCase {
	return []shapeCase{
		{"成功响应", map[string]any{"code": 0, "msg": "success"}, "{\n\t\"code\" : 0,\n\t\"msg\" : \"success\"\n}\n"},
		{"错误码负数", map[string]any{"code": -100, "msg": "invalid secret"}, "{\n\t\"code\" : -100,\n\t\"msg\" : \"invalid secret\"\n}\n"},
		{"空数据数组", map[string]any{"code": 0, "data": []any{}}, "{\n\t\"code\" : 0,\n\t\"data\" : []\n}\n"},
		{
			"对象数组",
			map[string]any{"data": []any{map[string]any{"a": 1}, map[string]any{"a": 2}}},
			"{\n\t\"data\" : \n\t[\n\t\t{\n\t\t\t\"a\" : 1\n\t\t},\n\t\t{\n\t\t\t\"a\" : 2\n\t\t}\n\t]\n}\n",
		},
		{
			"嵌套对象",
			map[string]any{"data": map[string]any{"k": map[string]any{"z": true, "y": nil}}},
			"{\n\t\"data\" : \n\t{\n\t\t\"k\" : \n\t\t{\n\t\t\t\"y\" : null,\n\t\t\t\"z\" : true\n\t\t}\n\t}\n}\n",
		},
		{
			"长整数",
			map[string]any{"bytes": uint64(math.MaxUint64), "ts": int64(math.MinInt64)},
			"{\n\t\"bytes\" : 18446744073709551615,\n\t\"ts\" : -9223372036854775808\n}\n",
		},
		{"中文引号反斜杠换行emoji", "中\n\"\\😀", "\"\\u4e2d\\n\\\"\\\\\\ud83d\\ude00\"\n"},
		{"浮点整数补点零", []any{1.0, 0.5, math.Copysign(0, -1), 1e20}, "[\n\t1.0,\n\t0.5,\n\t-0.0,\n\t1e+20\n]\n"},
		{"特殊浮点", []any{math.NaN(), math.Inf(1), math.Inf(-1)}, "[\n\tnull,\n\t1e+9999,\n\t-1e+9999\n]\n"},
		{"空键", map[string]any{"": 1}, "{\n\t\"\" : 1\n}\n"},
		{"字节序键", map[string]any{"b": 1, "B": 2, "a": 3, "é": 4}, "{\n\t\"B\" : 2,\n\t\"a\" : 3,\n\t\"b\" : 1,\n\t\"\\u00e9\" : 4\n}\n"},
		{"json.Number", []any{json.Number("12"), json.Number("1.5"), json.Number("18446744073709551615")}, "[\n\t12,\n\t1.5,\n\t18446744073709551615\n]\n"},
	}
}

// namedCode 用来验证自定义命名的基础类型也能写出。
type namedCode int

// TestMarshalReflectTypes 验证 map[string]string、[]string、指针、自定义命名类型等便利类型。
func TestMarshalReflectTypes(t *testing.T) {
	n := 7
	var nilPtr *int
	in := map[string]any{
		"m":    map[string]string{"b": "2", "a": "1"},
		"s":    []string{"x", "y"},
		"ptr":  &n,
		"nptr": nilPtr,
		"code": namedCode(-3),
		"rows": []map[string]any{{"id": uint8(1)}},
		"nils": []int(nil),
		"f32":  float32(0.5),
	}
	got, err := Marshal(in)
	mustNoErr(t, err)
	want := "{\n\t\"code\" : -3,\n\t\"f32\" : 0.5,\n\t\"m\" : \n\t{\n\t\t\"a\" : \"1\",\n\t\t\"b\" : \"2\"\n\t},\n" +
		"\t\"nils\" : [],\n\t\"nptr\" : null,\n\t\"ptr\" : 7,\n\t\"rows\" : \n\t[\n\t\t{\n\t\t\t\"id\" : 1\n\t\t}\n\t],\n" +
		"\t\"s\" : \n\t[\n\t\t\"x\",\n\t\t\"y\"\n\t]\n}\n"
	if string(got) != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// TestMarshalUnsupported 不支持的类型必须返回错误，不能静默输出。
func TestMarshalUnsupported(t *testing.T) {
	bad := []any{
		make(chan int),
		func() {},
		struct{ A int }{1},
		map[int]string{1: "a"},
		[]any{1, make(chan int)},
		map[string]any{"k": func() {}},
		json.Number("abc"),
	}
	for i, v := range bad {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			if got, err := Marshal(v); err == nil {
				t.Fatalf("应返回错误，得到 %q", got)
			}
		})
	}
}

// TestMarshalConcurrent 多个 goroutine 同时写出同一份数据，用 -race 检查没有共享状态。
func TestMarshalConcurrent(t *testing.T) {
	in := map[string]any{"a": []any{1, "中", map[string]any{"b": 2.5}}}
	want, err := Marshal(in)
	mustNoErr(t, err)
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := Marshal(in)
			if err != nil || string(got) != string(want) {
				errs <- errors.New("并发写出结果不一致")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// namedKinds 用来覆盖自定义命名的各种基础类型。
type (
	namedBool  bool
	namedStr   string
	namedUint  uint16
	namedFloat float32
)

// TestMarshalNamedScalars 自定义命名的 bool、string、uint、float 类型按底层类型写出。
func TestMarshalNamedScalars(t *testing.T) {
	got, err := Marshal([]any{namedBool(true), namedStr("中"), namedUint(9), namedFloat(1.5)})
	mustNoErr(t, err)
	want := "[\n\ttrue,\n\t\"\\u4e2d\",\n\t9,\n\t1.5\n]\n"
	if string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestMarshalTruncatedUTF8 非法或被截断的 UTF-8 序列：剩余字节不足时不吃后续字节，
// 其余按官方版 utf8ToCodepoint 规则变成 \ufffd。
func TestMarshalTruncatedUTF8(t *testing.T) {
	cases := map[string]string{
		"\xc3":             `"\ufffd"`,
		"\xe4\xb8":         `"\ufffd\ufffd"`,
		"\xf0\x9f\x98":     `"\ufffd\u07d8"`, // 0x9f 0x98 被当成 2 字节序列
		"\xf8":             `"\ufffd"`,
		"\xc0\x80":         `"\ufffd"`,
		"\xe0\x80\x80":     `"\ufffd"`,
		"\xf0\x80\x80\x80": `"\ufffd"`,
		"a\x80b":           `"a\ufffd"`, // 官方版把 0x80 当 2 字节序列的首字节，连后面的 b 一起吃掉
	}
	for in, want := range cases {
		got, err := Marshal(in)
		mustNoErr(t, err)
		if string(got) != want+"\n" {
			t.Fatalf("Marshal(%q) = %q, want %q", in, got, want+"\n")
		}
	}
}
