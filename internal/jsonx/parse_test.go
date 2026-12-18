package jsonx

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// readerInput 是 reader 金样的输入描述：直接给文档字节，或者给「重复串」「嵌套」的生成规则。
type readerInput struct {
	DocHex    string `json:"doc_hex"`
	DocRepeat *struct {
		Count     int    `json:"count"`
		PrefixHex string `json:"prefix_hex"`
		RepeatHex string `json:"repeat_hex"`
		SuffixHex string `json:"suffix_hex"`
	} `json:"doc_repeat"`
	Nest *struct {
		Depth    int    `json:"depth"`
		OpenHex  string `json:"open_hex"`
		CoreHex  string `json:"core_hex"`
		CloseHex string `json:"close_hex"`
	} `json:"nest"`
}

// doc 还原金样里的文档字节。
func (in readerInput) doc(t *testing.T) []byte {
	t.Helper()
	hexOf := func(s string) string {
		b, err := golden.Hex(s)
		mustNoErr(t, err)
		return string(b)
	}
	switch {
	case in.DocRepeat != nil:
		r := in.DocRepeat
		return []byte(hexOf(r.PrefixHex) + strings.Repeat(hexOf(r.RepeatHex), r.Count) + hexOf(r.SuffixHex))
	case in.Nest != nil:
		n := in.Nest
		return []byte(strings.Repeat(hexOf(n.OpenHex), n.Depth) + hexOf(n.CoreHex) + strings.Repeat(hexOf(n.CloseHex), n.Depth))
	}
	return []byte(hexOf(in.DocHex))
}

// parseDeviations 列出 Parse 与官方版（遗留 Reader，请求体用它）接受/拒绝结论不同的用例及原因。
// 这些都是手写畸形文本才会碰到的写法，真实客户端不会发送，已登记在 docs/deviations.md。
// 值为 Go 版的实际结论（true 表示接受）。
var parseDeviations = map[string]struct {
	goAccepts bool
	reason    string
}{
	"err_surrogate_expect_u":  {true, "官方版拒绝孤立的代理项转义，标准库接受并替换为 U+FFFD"},
	"str_lone_high_surrogate": {true, "同上"},
	"cmt_before_colon":        {true, "官方版不允许键和冒号之间有注释，Go 版的注释预处理会放行"},
	"lit_neg_Infinity":        {false, "官方版遗留 Reader 接受 -Infinity，标准库不接受"},
	"num_one_dot":             {false, "官方版接受 1. 这种写法，标准库不接受"},
	"num_trailing_dot":        {false, "同上"},
	"partial_number":          {false, "同上"},
	"err_number_minus_dot":    {false, "官方版接受 -.5，标准库不接受"},
	"num_double_minus":        {false, "官方版接受 --1，标准库不接受"},
}

// TestParseGoldenReader 把官方版 jsoncpp 遗留 Reader 的金样逐条交给 Parse：
// 接受/拒绝的结论必须一致（parseDeviations 里列出的除外），接受时解析出的值再写出必须和官方版一致
// （带注释的用例官方版会把注释原样写回，Go 版不保留注释，只比较是否接受）。
func TestParseGoldenReader(t *testing.T) {
	var g struct {
		Probe    string `json:"probe"`
		Upstream string `json:"upstream"`
		Cases    []struct {
			Name   string          `json:"name"`
			Input  readerInput     `json:"input"`
			Expect json.RawMessage `json:"expect"`
		} `json:"cases"`
	}
	mustNoErr(t, golden.Load("jsoncpp_reader", &g))
	if len(g.Cases) < 160 {
		t.Fatalf("reader 金样只有 %d 条", len(g.Cases))
	}
	for _, c := range g.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var exp struct {
				Legacy struct {
					Ok     bool            `json:"ok"`
					Styled json.RawMessage `json:"styled"`
				} `json:"legacy"`
			}
			mustNoErr(t, json.Unmarshal(c.Expect, &exp))
			v, err := Parse(c.Input.doc(t))
			want := exp.Legacy.Ok
			if dev, ok := parseDeviations[c.Name]; ok {
				want = dev.goAccepts
			}
			if (err == nil) != want {
				t.Fatalf("Parse 接受=%v，期望 %v（官方版 %v）: %v", err == nil, want, exp.Legacy.Ok, err)
			}
			if err == nil && exp.Legacy.Ok && !strings.HasPrefix(c.Name, "cmt_") && c.Name != "num_leading_zero" {
				out, merr := Marshal(v)
				mustNoErr(t, merr)
				checkStyled(t, out, exp.Legacy.Styled)
			}
		})
	}
}

// TestParseDeviationsStillDeviate 偏差表里的每一条都必须真的和官方版不同，避免登记过时。
func TestParseDeviationsStillDeviate(t *testing.T) {
	var g struct {
		Probe    string `json:"probe"`
		Upstream string `json:"upstream"`
		Cases    []struct {
			Name   string          `json:"name"`
			Input  json.RawMessage `json:"input"`
			Expect json.RawMessage `json:"expect"`
		} `json:"cases"`
	}
	mustNoErr(t, golden.Load("jsoncpp_reader", &g))
	seen := 0
	for _, c := range g.Cases {
		if _, ok := parseDeviations[c.Name]; !ok {
			continue
		}
		seen++
		var exp struct {
			Legacy struct {
				Ok bool `json:"ok"`
			} `json:"legacy"`
		}
		mustNoErr(t, json.Unmarshal(c.Expect, &exp))
		if exp.Legacy.Ok == parseDeviations[c.Name].goAccepts {
			t.Fatalf("%s 与官方版结论相同，不应登记为偏差", c.Name)
		}
	}
	if seen != len(parseDeviations) {
		t.Fatalf("偏差表有 %d 条，金样里只找到 %d 条", len(parseDeviations), seen)
	}
}

// TestParseValues 检查 Parse 返回的值类型：数字保持 json.Number，长整数不丢精度。
func TestParseValues(t *testing.T) {
	v, err := Parse([]byte(`{"a":18446744073709551615,"b":[1.5,"x",null,true],"c":{}}`))
	mustNoErr(t, err)
	m := v.(map[string]any)
	if m["a"] != json.Number("18446744073709551615") {
		t.Fatalf("a = %#v", m["a"])
	}
	if arr := m["b"].([]any); arr[0] != json.Number("1.5") || arr[1] != "x" || arr[2] != nil || arr[3] != true {
		t.Fatalf("b = %#v", m["b"])
	}
}

// TestParseInvalid 空串、纯空白、半截文档、非法字面量都必须报错。
func TestParseInvalid(t *testing.T) {
	for _, doc := range []string{"", "   ", "{", `{"a":`, `{"a" 1}`, "nul", `"abc`, "/* 没有结束", "[1,2", "}"} {
		if v, err := Parse([]byte(doc)); err == nil {
			t.Fatalf("Parse(%q) 应报错，得到 %#v", doc, v)
		}
	}
}

// TestParseTrailingIgnored 根值后面的多余内容被忽略（官方版只解析第一个完整的值）。
func TestParseTrailingIgnored(t *testing.T) {
	for _, doc := range []string{`{"a":1}garbage`, "{\"a\":1}\n/* 没有结束", `{"a":1}}}}`, `{"a":1} {"b":2}`} {
		v, err := Parse([]byte(doc))
		mustNoErr(t, err)
		if m := v.(map[string]any); len(m) != 1 || m["a"] != json.Number("1") {
			t.Fatalf("Parse(%q) = %#v", doc, v)
		}
	}
}

// TestParseNestingLimit 嵌套 999 层可以，1000 层报错（官方版 stackLimit）。
func TestParseNestingLimit(t *testing.T) {
	deep := func(n int) []byte { return []byte(strings.Repeat("[", n) + "1" + strings.Repeat("]", n)) }
	if _, err := Parse(deep(999)); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(deep(1000)); err == nil {
		t.Fatal("1000 层应报错")
	}
}

// TestParseStringsAndComments 字符串里的注释符号、转义引号不能被当成注释处理。
func TestParseStringsAndComments(t *testing.T) {
	v, err := Parse([]byte("{\"u\":\"http://a/*b*/c\", // 行注释\n\"q\":\"\\\"//\",\"t\":\"a\tb\"}"))
	mustNoErr(t, err)
	m := v.(map[string]any)
	if m["u"] != "http://a/*b*/c" || m["q"] != `"//` || m["t"] != "a\tb" {
		t.Fatalf("m = %#v", m)
	}
}

// TestParseRoundTrip 写出再解析，值保持不变。
func TestParseRoundTrip(t *testing.T) {
	in := map[string]any{"s": "中\n\"😀", "n": []any{int64(-1), 2.5, nil, true}}
	b, err := Marshal(in)
	mustNoErr(t, err)
	v, err := Parse(b)
	mustNoErr(t, err)
	b2, err := Marshal(v)
	mustNoErr(t, err)
	if string(b) != string(b2) {
		t.Fatalf("往返不一致\n%q\n%q", b, b2)
	}
}
