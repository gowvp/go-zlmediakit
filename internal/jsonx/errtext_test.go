package jsonx

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// 金样里 operator>>（stream）至少要有这么多条失败用例、成功用例，防止金样被改小后测试变成空转。
const (
	minFailedGolden = 60
	minOKGolden     = 60
)

// TestErrorTextGoldenReader 把官方版 jsoncpp 读取器金样里 operator>>（stream）的结论逐条对一遍：
// 官方版报了 exception 的，ErrorText 必须逐字相同；官方版能解析的，ErrorText 必须报告没有错误。
func TestErrorTextGoldenReader(t *testing.T) {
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
	failedCases, okCases := 0, 0
	for _, c := range g.Cases {
		var exp struct {
			Stream struct {
				Exception json.RawMessage `json:"exception"`
			} `json:"stream"`
		}
		mustNoErr(t, json.Unmarshal(c.Expect, &exp))
		text, failed := ErrorText(c.Input.doc(t))
		if len(exp.Stream.Exception) == 0 {
			okCases++
			if failed {
				t.Errorf("%s: 官方版能解析，ErrorText 却报错 %q", c.Name, text)
			}
			continue
		}
		failedCases++
		var want string
		mustNoErr(t, json.Unmarshal(exp.Stream.Exception, &want))
		if !failed || text != want {
			t.Errorf("%s: ErrorText = (%q, %v)，官方版 %q", c.Name, text, failed, want)
		}
	}
	if failedCases < minFailedGolden || okCases < minOKGolden {
		t.Fatalf("金样只有 %d 条失败、%d 条成功用例，核对不充分", failedCases, okCases)
	}
}

// TestErrorTextLocation 行列号的数法：\n、\r\n、单独的 \r 都算一次换行；UTF-8 BOM 不占列；列按字节数。
func TestErrorTextLocation(t *testing.T) {
	const syntax = "  Syntax error: value, object or array expected.\n"
	cases := []struct {
		name, doc, want string
	}{
		{"换行后的第三行", "\n\n  x", "* Line 3, Column 3\n" + syntax},
		{"回车换行算一次换行", "\r\n\r\nx", "* Line 3, Column 1\n" + syntax},
		{"单独的回车算换行", "\rx", "* Line 2, Column 1\n" + syntax},
		{"BOM 不占列", "\xEF\xBB\xBFx", "* Line 1, Column 1\n" + syntax},
		{"BOM 后有空白", "\xEF\xBB\xBF  x", "* Line 1, Column 3\n" + syntax},
		{"列按字节数", "[\"中\",x]", "* Line 1, Column 8\n" + syntax},
		{"注释后换行再出错", "// 注释\n  oops", "* Line 2, Column 3\n" + syntax},
	}
	for _, c := range cases {
		if got, failed := ErrorText([]byte(c.doc)); !failed || got != c.want {
			t.Errorf("%s: ErrorText(%q) = (%q, %v)，想要 %q", c.name, c.doc, got, failed, c.want)
		}
	}
}

// TestErrorTextFirstErrorOnly 值后面的多余内容不报错；文档里有多处错误时只报最先遇到的那一处。
func TestErrorTextFirstErrorOnly(t *testing.T) {
	for _, doc := range []string{`{"code":0} 后面随便写点什么`, "1 2 3", "[] ]", `{"a":1}}`} {
		if got, failed := ErrorText([]byte(doc)); failed {
			t.Errorf("ErrorText(%q) = %q，官方版只读第一个完整的值，不该报错", doc, got)
		}
	}
	got, failed := ErrorText([]byte(`{"a":[1,,2],"b":}`))
	want := "* Line 1, Column 9\n  Syntax error: value, object or array expected.\n"
	if !failed || got != want {
		t.Errorf("多处错误: ErrorText = (%q, %v)，想要 %q", got, failed, want)
	}
}

// TestErrorTextNesting 嵌套 999 层可以，1000 层官方版抛异常，文字固定、不带行列号；
// 异常在读到最深一层时才抛，所以前面没有别的错误时才会走到。
func TestErrorTextNesting(t *testing.T) {
	deep := func(n int) []byte { return []byte(strings.Repeat("[", n) + "1" + strings.Repeat("]", n)) }
	if got, failed := ErrorText(deep(999)); failed {
		t.Fatalf("999 层不该报错: %q", got)
	}
	if got, failed := ErrorText(deep(1000)); !failed || got != "Exceeded stackLimit in readValue()." {
		t.Fatalf("1000 层: (%q, %v)", got, failed)
	}
	obj := strings.Repeat(`{"a":`, 1000) + "1" + strings.Repeat("}", 1000)
	if got, failed := ErrorText([]byte(obj)); !failed || got != stackLimitText {
		t.Fatalf("1000 层对象: (%q, %v)", got, failed)
	}
}

// TestErrorTextNeverPanics 各种截断、乱码、边界输入都不能 panic，而且 Parse 拒绝的文档里，
// 官方版也拒绝的，ErrorText 必须给出非空文字。
func TestErrorTextNeverPanics(t *testing.T) {
	docs := []string{
		"", " ", "\x00", "{", "[", `"`, `"\`, `"\u`, `"\uD800\`, `"\uD800\u12`, "/", "/*", "/**", "/*/", "//", "-", "+", "-.", "1e", "1e+",
		`{"a"`, `{"a":`, `{"a":1`, `{"a":1,`, `[1`, `[1,`, `[/*`, "\xff\xfe", `{"a":"\q"}`, `{"a":tru}`, `{1:2}`,
	}
	for _, doc := range docs {
		text, failed := ErrorText([]byte(doc))
		if failed && text == "" {
			t.Errorf("ErrorText(%q) 报错但文字为空", doc)
		}
	}
	// 同一份文档截断到任意长度都不能 panic。
	full := `{"code":0,"msg":"\u4e2d\ud83d\ude00","list":[1,2.5e3,-1,true,null,{"k":"v"}] /* c */}`
	for i := range len(full) + 1 {
		ErrorText([]byte(full[:i]))
	}
}
