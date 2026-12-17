package harness

import (
	"strings"
	"testing"
)

// TestParseJSONPath_edges 路径长度的上限、转义写到一半、首段不是合法键名这几个边角。
func TestParseJSONPath_edges(t *testing.T) {
	long := strings.Repeat("a", maxJSONPathLen)
	if segs, err := parseJSONPath(long); err != nil || len(segs) != 1 {
		t.Fatalf("恰好上限的路径应当合法: %v %v", segs, err)
	}
	if _, err := parseJSONPath(long + "a"); err == nil || err.Error() != "JSON 路径过长（位置 0）" {
		t.Fatalf("多一个字符应报过长，实际 %v", err)
	}
	cases := []struct{ path, want string }{
		{path: "[\"a\\", want: "JSON 路径转义不完整（位置 3）"},
		{path: "!a", want: "JSON 路径语法错误（位置 0）"},
	}
	for _, tc := range cases {
		if _, err := parseJSONPath(tc.path); err == nil || err.Error() != tc.want {
			t.Errorf("路径 %q: 期望错误 %q，实际 %v", tc.path, tc.want, err)
		}
	}
}

// TestParseJSONPath_truncated 方括号分段写到一半、缺右括号、下标不是数字或超出整数范围时，
// 都要报出明确的错误和位置（位置是 [ 所在的下标，字符串内的问题报字符串里的位置），不能越界取字符。
func TestParseJSONPath_truncated(t *testing.T) {
	cases := []struct{ path, want string }{
		{`a[`, "JSON 路径语法错误（位置 1）"},
		{`a[*`, "JSON 路径语法错误（位置 1）"},
		{`a[*x]`, "JSON 路径语法错误（位置 1）"},
		{`a[1`, "JSON 路径语法错误（位置 1）"},
		{`a[1x]`, "JSON 路径语法错误（位置 1）"},
		{`a[]`, "JSON 路径语法错误（位置 1）"},
		{`a[-1]`, "JSON 路径语法错误（位置 1）"},
		{`a[99999999999999999999]`, "JSON 路径下标非法（位置 1）"},
		{`a["x"`, "JSON 路径缺少 ]（位置 5）"},
		{`a["x"y`, "JSON 路径缺少 ]（位置 5）"},
		{`a["x`, "JSON 路径字符串未闭合（位置 4）"},
		{`a["`, "JSON 路径字符串未闭合（位置 3）"},
		{`a["\q"]`, "JSON 路径转义不支持 'q'（位置 3）"},
	}
	for _, tc := range cases {
		if segs, err := parseJSONPath(tc.path); err == nil || err.Error() != tc.want {
			t.Errorf("路径 %q: 期望错误 %q，实际 %v（分段 %+v）", tc.path, tc.want, err, segs)
		}
	}
}

// TestLocateJSONValues_badPath 路径本身有语法错误时，定位函数把这个错误交给调用方，不返回空结果。
func TestLocateJSONValues_badPath(t *testing.T) {
	spans, err := locateJSONValues([]byte(`{"a":1}`), "a[")
	if err == nil || err.Error() != "JSON 路径语法错误（位置 1）" || spans != nil {
		t.Fatalf("spans=%v err=%v", spans, err)
	}
}

// TestParseJSONPath_keyChars 点分路径里的键名可以含大小写字母、数字、下划线和连字符，区间两端的字符也合法；
// 紧挨着区间的字符（如 @ 和 [、空格）不属于键名，会在那里断开或报错。
func TestParseJSONPath_keyChars(t *testing.T) {
	segs, err := parseJSONPath("AZaz09_-.A.Z.a.z.0.9")
	if err != nil || len(segs) != 7 || segs[0].key != "AZaz09_-" || segs[1].key != "A" || segs[6].key != "9" {
		t.Fatalf("分段 %+v 错误 %v", segs, err)
	}
	for _, path := range []string{"a@b", "a b", "a/b"} {
		if _, err := parseJSONPath(path); err == nil {
			t.Errorf("路径 %q 含非法字符，应当报错", path)
		}
	}
}

// malformedLocateCases 是各种畸形 JSON 上定位路径的预期错误：扫描器必须把“哪里坏了”报出来，
// 不能把畸形的对象或数组当成空容器而悄悄报“没找到”。
var malformedLocateCases = []struct {
	name, raw, path, want string
}{
	{name: "空输入", raw: ``, path: `a`, want: "意外的 JSON 结束"},
	{name: "根对象未闭合", raw: `{"a":1`, path: `a`, want: "对象未闭合"},
	{name: "根数组未闭合", raw: `[1,2`, path: `[0]`, want: "数组未闭合"},
	{name: "根字符串未闭合", raw: `"abc`, path: `a`, want: "字符串未闭合"},
	{name: "根值是逗号", raw: `,`, path: `a`, want: "字面量为空"},
	{name: "根是数字却按键取值", raw: `123`, path: `a`, want: "路径需要对象"},
	{name: "对象缺少冒号", raw: `{"a" 1}`, path: `a`, want: "路径需要对象"},
	{name: "对象缺少冒号且后面接着值", raw: `{"a"x1}`, path: `a`, want: "路径需要对象"},
	{name: "对象的键没有引号", raw: `{a:1}`, path: `a`, want: "路径需要对象"},
	{name: "对象的值为空", raw: `{"a":}`, path: `a`, want: "路径需要对象"},
	{name: "对象的两个键值对之间缺逗号", raw: `{"a":1 "b":2}`, path: `a`, want: "路径需要对象"},
	{name: "数组元素之间缺逗号", raw: `[1 2]`, path: `[0]`, want: "路径需要数组"},
	{name: "数组元素为空", raw: `[,]`, path: `[0]`, want: "路径需要数组"},
	{name: "数组下标越界", raw: `[1]`, path: `[1]`, want: "数组下标 1 越界"},
}

// TestLocateJSONValues_malformed 畸形 JSON 上定位路径必须得到明确的错误文本。
func TestLocateJSONValues_malformed(t *testing.T) {
	for _, tc := range malformedLocateCases {
		t.Run(tc.name, func(t *testing.T) {
			spans, err := locateJSONValues([]byte(tc.raw), tc.path)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("期望错误 %q，实际 %v（区间 %v）", tc.want, err, spans)
			}
		})
	}
}

// TestLocateJSONValues_bracketInString 数组里字符串内容含 ] 时，不能把它当成数组结束，下标定位仍然准确。
func TestLocateJSONValues_bracketInString(t *testing.T) {
	raw := []byte(`["]","x"]`)
	spans, err := locateJSONValues(raw, `[1]`)
	if err != nil || len(spans) != 1 || string(raw[spans[0].start:spans[0].end]) != `"x"` {
		t.Fatalf("区间 %v 错误 %v", spans, err)
	}
}

// TestLocateJSONValues_keyEscapes 对象里的键名按 JSON 规则解码后再和路径比对：
// \/、\uXXXX、代理对和空键都能找到，不能因为键里有转义就漏掉。
func TestLocateJSONValues_keyEscapes(t *testing.T) {
	raw := []byte(`{"a\/b":1,"\u00e9":2,"\ud83d\ude00":3,"":4,"x":5}`)
	cases := []struct{ path, want string }{
		{`["a/b"]`, "1"},
		{`["é"]`, "2"},
		{`["😀"]`, "3"},
		{`[""]`, "4"},
		{`x`, "5"},
	}
	for _, tc := range cases {
		spans, err := locateJSONValues(raw, tc.path)
		if err != nil || len(spans) != 1 {
			t.Fatalf("路径 %q: 区间 %v 错误 %v", tc.path, spans, err)
		}
		if got := string(raw[spans[0].start:spans[0].end]); got != tc.want {
			t.Errorf("路径 %q: 值 %q，期望 %q", tc.path, got, tc.want)
		}
	}
}

// TestScanStringEnd 字符串扫描：起始位置不是引号（包括已到末尾）、引号没有闭合、结尾是转义的引号，
// 都报明确的错误，不越界访问。
func TestScanStringEnd(t *testing.T) {
	cases := []struct {
		raw     string
		i       int
		want    int
		wantErr string
	}{
		{raw: `"ab"`, want: 4},
		{raw: `x"ab"`, i: 1, want: 5},
		{raw: `"a\"b"`, want: 6},
		{raw: ``, wantErr: "字符串缺少起始引号"},
		{raw: `ab`, wantErr: "字符串缺少起始引号"},
		{raw: `"`, wantErr: "字符串未闭合"},
		{raw: `"ab`, wantErr: "字符串未闭合"},
		{raw: `"a\"`, wantErr: "字符串未闭合"},
	}
	for _, tc := range cases {
		got, err := scanStringEnd([]byte(tc.raw), tc.i)
		if tc.wantErr != "" {
			if err == nil || err.Error() != tc.wantErr {
				t.Errorf("%q: 期望错误 %q，实际 %v", tc.raw, tc.wantErr, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%q: 期望 %d，实际 %d %v", tc.raw, tc.want, got, err)
		}
	}
}

// TestParseObject_truncatedSpan 对象区间在任意位置被截断时：缺冒号、没闭合报明确的错误，
// 只是少了右花括号但已读到的键值对完整时返回这些键值对；任何情况都不越界访问。
func TestParseObject_truncatedSpan(t *testing.T) {
	cases := []struct {
		raw       string
		wantPairs int
		wantErr   string
	}{
		{raw: `{`},
		{raw: `{ `},
		{raw: `{"a"`, wantErr: "对象缺少冒号"},
		{raw: `{"a" `, wantErr: "对象缺少冒号"},
		{raw: `{"a":1`, wantErr: "对象未闭合"},
		{raw: `{"a":1 `, wantErr: "对象未闭合"},
		{raw: `{"a":1,`, wantPairs: 1},
		{raw: `{"a":1}`, wantPairs: 1},
		{raw: `{"a":1,"b":2}`, wantPairs: 2},
	}
	for _, tc := range cases {
		obj, err := parseObject([]byte(tc.raw), 0, len(tc.raw))
		if tc.wantErr != "" {
			if err == nil || err.Error() != tc.wantErr {
				t.Errorf("%q: 期望错误 %q，实际 %v", tc.raw, tc.wantErr, err)
			}
			continue
		}
		if err != nil || len(obj.pairs) != tc.wantPairs {
			t.Errorf("%q: 键值对 %d 个，错误 %v，期望 %d 个", tc.raw, len(obj.pairs), err, tc.wantPairs)
		}
	}
}

// TestParseArray_truncatedSpan 数组区间在任意位置被截断都报“数组未闭合”，完整的数组按元素个数返回，不越界访问。
func TestParseArray_truncatedSpan(t *testing.T) {
	cases := []struct {
		raw       string
		wantItems int
		wantErr   string
	}{
		{raw: `[`, wantErr: "数组未闭合"},
		{raw: `[ `, wantErr: "数组未闭合"},
		{raw: `[1`, wantErr: "数组未闭合"},
		{raw: `[1 `, wantErr: "数组未闭合"},
		{raw: `[1,`, wantErr: "数组未闭合"},
		{raw: `[]`},
		{raw: `[1]`, wantItems: 1},
		{raw: `[1,2]`, wantItems: 2},
	}
	for _, tc := range cases {
		arr, err := parseArray([]byte(tc.raw), 0, len(tc.raw))
		if tc.wantErr != "" {
			if err == nil || err.Error() != tc.wantErr {
				t.Errorf("%q: 期望错误 %q，实际 %v", tc.raw, tc.wantErr, err)
			}
			continue
		}
		if err != nil || len(arr.items) != tc.wantItems {
			t.Errorf("%q: 元素 %d 个，错误 %v，期望 %d 个", tc.raw, len(arr.items), err, tc.wantItems)
		}
	}
}
