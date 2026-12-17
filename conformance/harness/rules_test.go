package harness

import (
	"slices"
	"testing"
)

// testVars 返回规则测试共用的变量表：http.port 固定为 9000。
func testVars() *varTable {
	v := newVarTable()
	v.set("http.port", "9000")
	return v
}

// mustCompile 把规则编译成内部形式，失败就终止测试。
func mustCompile(t *testing.T, rules ...Rule) []compiledRule {
	t.Helper()
	c, err := compileRules(rules)
	if err != nil {
		t.Fatalf("compileRules: %v", err)
	}
	return c
}

// compileCase 是一条“非法规则必须被拒绝”的用例，want 是完整的错误文本。
type compileCase struct {
	name  string
	rules []Rule
	want  string
}

// compileCases 覆盖规则字段组合的每一种非法写法，错误文本逐字核对。
var compileCases = []compileCase{
	{"缺少Reason", []Rule{{In: InBody, Equals: "a"}}, "规则 #1: 缺少 Reason"},
	{"Reason只有空白", []Rule{{In: InBody, Equals: "a", Reason: " \t"}}, "规则 #1: 缺少 Reason"},
	{"缺少位置", []Rule{{Equals: "a", Reason: "r"}}, "规则 #1: 缺少作用位置 In"},
	{"Equals和Shape都没有", []Rule{{In: InBody, Reason: "r"}}, "规则 #1: 必须且只能指定 Equals 或 Shape 之一"},
	{"Equals和Shape都有", []Rule{{In: InBody, Equals: "a", Shape: "b", Tag: "t", Reason: "r"}}, "规则 #1: 必须且只能指定 Equals 或 Shape 之一"},
	{"Shape缺Tag", []Rule{{In: InBody, Shape: "b", Reason: "r"}}, `规则 #1: Shape 的 Tag 必须只含小写字母、数字和下划线，实际是 ""`},
	{"Tag大写", []Rule{{In: InBody, Shape: "b", Tag: "BAD", Reason: "r"}}, `规则 #1: Shape 的 Tag 必须只含小写字母、数字和下划线，实际是 "BAD"`},
	{"Equals带Tag", []Rule{{In: InBody, Equals: "a", Tag: "t", Reason: "r"}}, "规则 #1: Tag 只用于 Shape，Equals 规则不能设置 Tag"},
	{"Shape正则非法", []Rule{{In: InBody, Shape: "[", Tag: "t", Reason: "r"}}, "规则 #1: Shape 正则非法: error parsing regexp: missing closing ]: `[`"},
	{"Shape的QE转义吞掉外层括号", []Rule{{In: InBody, Shape: `\Qab`, Tag: "t", Reason: "r"}}, "规则 #1: Shape 正则无法整串匹配: error parsing regexp: missing closing ): `^(?:\\Qab)$`"},
	{"Regex非法", []Rule{{In: InBody, Regex: "(", Equals: "a", Reason: "r"}}, "规则 #1: Regex 非法: error parsing regexp: missing closing ): `(`"},
	{"Path和Regex同时设", []Rule{{In: InBody, Path: "a", Regex: "b", Equals: "x", Reason: "r"}}, "规则 #1: Path 与 Regex 不能同时设置"},
	{"Path用在头上", []Rule{{In: InHeader("X-A"), Path: "a", Equals: "x", Reason: "r"}}, `规则 #1: Path 只能用于 InBody，当前是 InHeader("X-A")`},
	{"Path用在标准输出", []Rule{{In: InStdout, Path: "a", Equals: "x", Reason: "r"}}, "规则 #1: Path 只能用于 InBody，当前是 InStdout"},
	{"Path语法错误", []Rule{{In: InBody, Path: "a..b", Equals: "x", Reason: "r"}}, "规则 #1: Path 非法: JSON 路径语法错误（位置 2）"},
	{"头名为空", []Rule{{In: InHeader(""), Equals: "x", Reason: "r"}}, `规则 #1: InHeader 的头名不合法: ""`},
	{"头名含空格", []Rule{{In: InHeader("Bad Name"), Equals: "x", Reason: "r"}}, `规则 #1: InHeader 的头名不合法: "Bad Name"`},
	{"序号指向出错的那条", []Rule{{In: InBody, Equals: "a", Reason: "r"}, {In: InBody, Equals: "a"}}, "规则 #2: 缺少 Reason"},
}

// TestCompileRules_invalid 非法规则必须在用例启动时被拒绝，且错误文本指出序号和原因。
func TestCompileRules_invalid(t *testing.T) {
	for _, tc := range compileCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := compileRules(tc.rules)
			if err == nil {
				t.Fatalf("期望错误 %q，实际通过", tc.want)
			}
			if err.Error() != tc.want {
				t.Fatalf("错误文本不符\n期望: %s\n实际: %s", tc.want, err)
			}
		})
	}
}

// TestCompileRules_valid 合法规则的各种写法都能编译，包括整个值上的 Equals 与 Shape。
func TestCompileRules_valid(t *testing.T) {
	rules := []Rule{
		{In: InBody, Equals: "a", Reason: "整个值"},
		{In: InBody, Shape: `[0-9]+`, Tag: "n1", Reason: "整个值的形状"},
		{In: InBody, Path: `a[*]["x.y"]`, Equals: "1", Reason: "路径"},
		{In: InBody, Regex: `p=(\d+)`, Shape: `\d+`, Tag: "p", Reason: "正则"},
		{In: InHeader("Set-Cookie"), Regex: `^a=([^;]+)`, Shape: `\w+`, Tag: "c", Reason: "头"},
		{In: InStdout, Regex: `v(\d+)`, Equals: "1", Reason: "标准输出"},
		{In: InStderr, Equals: "e", Reason: "标准错误"},
	}
	c, err := compileRules(rules)
	if err != nil {
		t.Fatal(err)
	}
	if len(c) != len(rules) || c[6].n != 7 {
		t.Fatalf("编译结果数量或序号不对: %d 条, 最后序号 %d", len(c), c[len(c)-1].n)
	}
}

// textCase 是一条文本规则用例：给定文本和规则，期望输出文本，或期望完整的错误文本。
type textCase struct {
	name    string
	text    string
	rules   []Rule
	want    string
	wantErr string
}

// pathPort 是 JSON 路径上的 Equals 规则，多个用例共用。
var pathPort = Rule{In: InBody, Path: "port", Equals: "{{http.port}}", Reason: "端口"}

// bodyPathCases 覆盖 JSON 路径规则：占位符、转义、布局保持、标量限制和未命中。
var bodyPathCases = []textCase{
	{name: "Equals展开变量并保存原文", text: `{"port":"9000","n":9000}`, rules: []Rule{pathPort}, want: `{"port":"{{http.port}}","n":9000}`},
	{name: "数字也写成字符串占位", text: `{"n":9000}`, rules: []Rule{{In: InBody, Path: "n", Equals: "9000", Reason: "r"}}, want: `{"n":"9000"}`},
	{name: "Equals不等", text: `{"port":"1"}`, rules: []Rule{pathPort}, wantErr: `规则 #1（InBody）: 路径 port: 期望 "9000", 实际 "1"（规则原因: 端口）`},
	{name: "路径没有命中", text: `{}`, rules: []Rule{pathPort}, wantErr: "规则 #1（InBody）没有命中任何值（规则原因: 端口）"},
	{name: "Shape必须整串匹配", text: `{"v":"abc123"}`, rules: []Rule{{In: InBody, Path: "v", Shape: `[0-9]+`, Tag: "n", Reason: "数字"}}, wantErr: `规则 #1（InBody）: 路径 v: 实际 "abc123" 不匹配 Shape "[0-9]+"（规则原因: 数字）`},
	{name: "Shape的分支也要整串匹配", text: `{"v":"ab"}`, rules: []Rule{{In: InBody, Path: "v", Shape: `a|b`, Tag: "n", Reason: "分支"}}, wantErr: `规则 #1（InBody）: 路径 v: 实际 "ab" 不匹配 Shape "a|b"（规则原因: 分支）`},
	{name: "Shape通过", text: `{"v":"123"}`, rules: []Rule{{In: InBody, Path: "v", Shape: `[0-9]+`, Tag: "n", Reason: "数字"}}, want: `{"v":"<ignored:n>"}`},
	{name: "反斜杠斜杠转义按JSON解码", text: `{"u":"a\/b"}`, rules: []Rule{{In: InBody, Path: "u", Equals: "a/b", Reason: "r"}}, want: `{"u":"a/b"}`},
	{name: "引号转义保持合法JSON", text: `{"u":"a\"b"}`, rules: []Rule{{In: InBody, Path: "u", Equals: `a"b`, Reason: "r"}}, want: `{"u":"a\"b"}`},
	{name: "非ASCII转义按字符比较", text: `{"name":"\u4e2d\u6587"}`, rules: []Rule{{In: InBody, Path: "name", Shape: `.+`, Tag: "name", Reason: "r"}}, want: `{"name":"<ignored:name>"}`},
	{name: "指向对象时报错", text: `{"o":{"a":1}}`, rules: []Rule{{In: InBody, Path: "o", Shape: `.+`, Tag: "t", Reason: "r"}}, wantErr: "规则 #1（InBody）: 路径 o: 指向的是对象或数组，只能作用于字符串、数字、布尔或 null"},
	{name: "星号命中多个且缺键的元素不算命中", text: `{"items":[{"id":"a1"},{"id":"b2"},{"x":1}]}`, rules: []Rule{{In: InBody, Path: "items[*].id", Shape: `[a-z][0-9]`, Tag: "id", Reason: "r"}}, want: `{"items":[{"id":"<ignored:id>"},{"id":"<ignored:id>"},{"x":1}]}`},
	{name: "缩进换行键序都不动", text: "{\n\t\"code\" : 0,\n\t\"cookie\" : \"abc\"\n}\n", rules: []Rule{{In: InBody, Path: "cookie", Shape: `[a-z]+`, Tag: "c", Reason: "r"}}, want: "{\n\t\"code\" : 0,\n\t\"cookie\" : \"<ignored:c>\"\n}\n"},
	{name: "未知变量", text: `{"a":"1"}`, rules: []Rule{{In: InBody, Path: "a", Equals: "{{nope}}", Reason: "r"}}, wantErr: `规则 #1（InBody）: 路径 a: 未知变量 "nope"`},
	{name: "按顺序依次执行多条", text: `{"a":"1","b":"2"}`, rules: []Rule{{In: InBody, Path: "a", Shape: `1`, Tag: "x", Reason: "r"}, {In: InBody, Path: "b", Shape: `2`, Tag: "y", Reason: "r"}}, want: `{"a":"<ignored:x>","b":"<ignored:y>"}`},
	{name: "第二条没命中时序号是2", text: `{"a":"1"}`, rules: []Rule{{In: InBody, Path: "a", Shape: `1`, Tag: "x", Reason: "r"}, {In: InBody, Path: "b", Shape: `2`, Tag: "y", Reason: "第二条"}}, wantErr: "规则 #2（InBody）没有命中任何值（规则原因: 第二条）"},
}

// bodyWholeAndRegexCases 覆盖整个值规则和正则规则。
var bodyWholeAndRegexCases = []textCase{
	{name: "整体Equals通过", text: "fixed", rules: []Rule{{In: InBody, Equals: "fixed", Reason: "r"}}, want: "fixed"},
	{name: "整体Equals不等", text: "other", rules: []Rule{{In: InBody, Equals: "fixed", Reason: "r"}}, wantErr: `规则 #1（InBody）: 期望 "fixed", 实际 "other"（规则原因: r）`},
	{name: "整体Shape通过", text: "12345", rules: []Rule{{In: InBody, Shape: `[0-9]+`, Tag: "num", Reason: "r"}}, want: "<ignored:num>"},
	{name: "整体Shape不通过", text: "12a45", rules: []Rule{{In: InBody, Shape: `[0-9]+`, Tag: "num", Reason: "r"}}, wantErr: `规则 #1（InBody）: 实际 "12a45" 不匹配 Shape "[0-9]+"（规则原因: r）`},
	{name: "正则用第一个捕获组并替换所有匹配", text: "port=80; port=81", rules: []Rule{{In: InBody, Regex: `port=([0-9]+)`, Shape: `[0-9]+`, Tag: "port", Reason: "r"}}, want: "port=<ignored:port>; port=<ignored:port>"},
	{name: "正则没有捕获组时用整个匹配", text: "a1b22c", rules: []Rule{{In: InBody, Regex: `[0-9]+`, Shape: `[0-9]+`, Tag: "n", Reason: "r"}}, want: "a<ignored:n>b<ignored:n>c"},
	{name: "正则匹配到的值不等", text: "port=80; port=81", rules: []Rule{{In: InBody, Regex: `port=([0-9]+)`, Equals: "80", Reason: "r"}}, wantErr: `规则 #1（InBody）: 正则 "port=([0-9]+)" 匹配到的值: 期望 "80", 实际 "81"（规则原因: r）`},
	{name: "正则没有任何匹配", text: "nothing", rules: []Rule{{In: InBody, Regex: `port=([0-9]+)`, Shape: `[0-9]+`, Tag: "p", Reason: "找端口"}}, wantErr: "规则 #1（InBody）没有命中任何值（规则原因: 找端口）"},
	{name: "捕获组没参与的匹配不算命中", text: "x x1", rules: []Rule{{In: InBody, Regex: `x([0-9])?`, Shape: `[0-9]`, Tag: "n", Reason: "r"}}, want: "x x<ignored:n>"},
	{name: "Equals原文里的引号不加工", text: `say "hi"`, rules: []Rule{{In: InBody, Regex: `say ("hi")`, Equals: `"hi"`, Reason: "r"}}, want: `say "hi"`},
}

// runTextCases 逐条运行文本规则用例，输出和错误文本都逐字核对。
func runTextCases(t *testing.T, cases []textCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rules := mustCompile(t, tc.rules...)
			got, err := applyTextRules([]byte(tc.text), rules, whereBody, testVars())
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("错误文本不符\n期望: %s\n实际: %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("意外错误: %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("输出不符\n期望: %q\n实际: %q", tc.want, got)
			}
		})
	}
}

// TestApplyTextRules_path JSON 路径规则的输出文本和错误文本逐字核对。
func TestApplyTextRules_path(t *testing.T) {
	runTextCases(t, bodyPathCases)
}

// TestApplyTextRules_wholeAndRegex 整个值规则与正则规则的输出文本和错误文本逐字核对。
func TestApplyTextRules_wholeAndRegex(t *testing.T) {
	runTextCases(t, bodyWholeAndRegexCases)
}

// TestApplyTextRules_invalidJSON 文本不是合法 JSON 时路径规则报错并带路径。
func TestApplyTextRules_invalidJSON(t *testing.T) {
	rules := mustCompile(t, Rule{In: InBody, Path: "a", Equals: "1", Reason: "r"})
	_, err := applyTextRules([]byte(`{"a":`), rules, whereBody, testVars())
	if err == nil {
		t.Fatal("期望报错")
	}
	const prefix = "规则 #1（InBody）: 路径 a: "
	if got := err.Error(); len(got) <= len(prefix) || got[:len(prefix)] != prefix {
		t.Fatalf("错误文本应以 %q 开头，实际 %q", prefix, got)
	}
}

// TestApplyTextRules_onlyOwnKind 只执行作用位置相同的规则，别的位置的规则既不执行也不要求命中。
func TestApplyTextRules_onlyOwnKind(t *testing.T) {
	rules := mustCompile(t,
		Rule{In: InBody, Equals: "body", Reason: "r"},
		Rule{In: InStdout, Shape: `o+`, Tag: "out", Reason: "r"},
		Rule{In: InStderr, Shape: `e+`, Tag: "err", Reason: "r"},
	)
	got, err := applyTextRules([]byte("ooo"), rules, whereStdout, testVars())
	if err != nil || string(got) != "<ignored:out>" {
		t.Fatalf("stdout: %q %v", got, err)
	}
	got, err = applyTextRules([]byte("eee"), rules, whereStderr, testVars())
	if err != nil || string(got) != "<ignored:err>" {
		t.Fatalf("stderr: %q %v", got, err)
	}
}

// TestApplyTextRules_doesNotMutateInput 规则只作用于副本，调用方传入的切片保持原样。
func TestApplyTextRules_doesNotMutateInput(t *testing.T) {
	in := []byte(`{"v":"123"}`)
	rules := mustCompile(t, Rule{In: InBody, Path: "v", Shape: `[0-9]+`, Tag: "n", Reason: "r"})
	if _, err := applyTextRules(in, rules, whereBody, testVars()); err != nil {
		t.Fatal(err)
	}
	if string(in) != `{"v":"123"}` {
		t.Fatalf("输入被改动: %q", in)
	}
}

// TestApplyTextRules_noRulesKeepsText 没有规则时原样返回（也是副本）。
func TestApplyTextRules_noRulesKeepsText(t *testing.T) {
	in := []byte("abc")
	got, err := applyTextRules(in, nil, whereBody, testVars())
	if err != nil || string(got) != "abc" {
		t.Fatalf("%q %v", got, err)
	}
	got[0] = 'x'
	if string(in) != "abc" {
		t.Fatal("返回值与输入共用了底层数组")
	}
}

// headerCase 是一条头规则用例：给定头列表和规则，期望输出头列表（写成“名: 值”文本）或错误文本。
type headerCase struct {
	name    string
	headers []Header
	rules   []Rule
	want    []string
	wantErr string
}

// headerCases 覆盖头规则：同名多个头、大小写、整个值、正则捕获组、不等和未命中。
var headerCases = []headerCase{
	{
		name:    "正则只改命中的那一条同名头",
		headers: []Header{{"Set-Cookie", "ZLM_UNLOGIN=abc123; path=/"}, {"Set-Cookie", "other=1"}},
		rules:   []Rule{{In: InHeader("set-cookie"), Regex: `^ZLM_UNLOGIN=([^;]+)`, Shape: `[a-z0-9]+`, Tag: "cookie", Reason: "随机"}},
		want:    []string{"Set-Cookie: ZLM_UNLOGIN=<ignored:cookie>; path=/", "Set-Cookie: other=1"},
	},
	{
		name:    "整个值的Equals",
		headers: []Header{{"Server", "ZLMediaKit"}},
		rules:   []Rule{{In: InHeader("SERVER"), Equals: "ZLMediaKit", Reason: "r"}},
		want:    []string{"Server: ZLMediaKit"},
	},
	{
		name:    "整个值的Shape",
		headers: []Header{{"X-Id", "42"}},
		rules:   []Rule{{In: InHeader("X-Id"), Shape: `[0-9]+`, Tag: "id", Reason: "r"}},
		want:    []string{"X-Id: <ignored:id>"},
	},
	{
		name:    "Equals不等",
		headers: []Header{{"Server", "Other"}},
		rules:   []Rule{{In: InHeader("Server"), Equals: "ZLMediaKit", Reason: "固定"}},
		wantErr: `规则 #1（InHeader("Server")）: 期望 "ZLMediaKit", 实际 "Other"（规则原因: 固定）`,
	},
	{
		name:    "没有同名头",
		headers: []Header{{"Server", "ZLMediaKit"}},
		rules:   []Rule{{In: InHeader("X-A"), Equals: "1", Reason: "必须有"}},
		wantErr: `规则 #1（InHeader("X-A")）没有命中任何头（规则原因: 必须有）`,
	},
	{
		name:    "有同名头但正则一次都没匹配",
		headers: []Header{{"Set-Cookie", "other=1"}},
		rules:   []Rule{{In: InHeader("Set-Cookie"), Regex: `^a=([^;]+)`, Equals: "1", Reason: "找a"}},
		wantErr: `规则 #1（InHeader("Set-Cookie")）没有命中任何头（规则原因: 找a）`,
	},
}

// formatHeaders 把头列表写成“名: 值”文本，方便逐条比较。
func formatHeaders(h []Header) []string {
	out := make([]string, len(h))
	for i, x := range h {
		out[i] = x.Name + ": " + x.Value
	}
	return out
}

// TestApplyHeaderRules 头规则的输出和错误文本逐字核对。
func TestApplyHeaderRules(t *testing.T) {
	for _, tc := range headerCases {
		t.Run(tc.name, func(t *testing.T) {
			rules := mustCompile(t, tc.rules...)
			got, err := applyHeaderRules(tc.headers, rules, testVars())
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("错误文本不符\n期望: %s\n实际: %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("意外错误: %v", err)
			}
			if g := formatHeaders(got); !slices.Equal(g, tc.want) {
				t.Fatalf("输出不符\n期望: %q\n实际: %q", tc.want, g)
			}
		})
	}
}

// TestApplyHeaderRules_doesNotMutateInput 头规则只作用于副本。
func TestApplyHeaderRules_doesNotMutateInput(t *testing.T) {
	in := []Header{{"X-Id", "42"}}
	rules := mustCompile(t, Rule{In: InHeader("X-Id"), Shape: `[0-9]+`, Tag: "id", Reason: "r"})
	if _, err := applyHeaderRules(in, rules, testVars()); err != nil {
		t.Fatal(err)
	}
	if in[0].Value != "42" {
		t.Fatalf("输入被改动: %v", in)
	}
}

// TestNormalizeResponseHeaders_date 内置规则把合法的 Date 换成占位符，名字大小写不敏感，不改输入。
func TestNormalizeResponseHeaders_date(t *testing.T) {
	in := []Header{{"date", "Thu, 17 Dec 2026 12:00:00 GMT"}, {"Server", "x"}}
	out, err := normalizeResponseHeaders(in)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"date: <ignored:date>", "Server: x"}
	if g := formatHeaders(out); !slices.Equal(g, want) {
		t.Fatalf("期望 %q 实际 %q", want, g)
	}
	if in[0].Value != "Thu, 17 Dec 2026 12:00:00 GMT" {
		t.Fatal("输入被改动")
	}
}

// TestNormalizeResponseHeaders_noDate 没有 Date 头时不报错也不改动。
func TestNormalizeResponseHeaders_noDate(t *testing.T) {
	out, err := normalizeResponseHeaders([]Header{{"Server", "x"}})
	if err != nil || len(out) != 1 || out[0].Value != "x" {
		t.Fatalf("%v %v", out, err)
	}
	if out, err = normalizeResponseHeaders(nil); err != nil || len(out) != 0 {
		t.Fatalf("%v %v", out, err)
	}
}

// TestNormalizeResponseHeaders_badDate Date 不是 HTTP-date 形状时必须报错，录制和比对都一样。
func TestNormalizeResponseHeaders_badDate(t *testing.T) {
	for _, v := range []string{"", "yesterday", "Thu, 17 Dec 2026 12:00:00 UTC", "xThu, 17 Dec 2026 12:00:00 GMT", "Thu, 17 Dec 2026 12:00:00 GMTx"} {
		_, err := normalizeResponseHeaders([]Header{{"Date", v}})
		want := `内置规则: 响应头 Date 的值 "` + v + `" 不是 HTTP-date 形状`
		if err == nil || err.Error() != want {
			t.Fatalf("值 %q: 期望 %q 实际 %v", v, want, err)
		}
	}
}

// TestCheckRuleKinds 作用位置不适用于观测种类的规则必须当场报错。
func TestCheckRuleKinds(t *testing.T) {
	rules := mustCompile(t,
		Rule{In: InBody, Equals: "a", Reason: "r"},
		Rule{In: InStdout, Equals: "a", Reason: "r"},
	)
	if err := checkRuleKinds(rules, "http", whereBody, whereHeader); err == nil || err.Error() != "规则 #2 的作用位置 InStdout 不适用于 http 观测" {
		t.Fatalf("http: %v", err)
	}
	if err := checkRuleKinds(rules, "cli", whereStdout, whereStderr); err == nil || err.Error() != "规则 #1 的作用位置 InBody 不适用于 cli 观测" {
		t.Fatalf("cli: %v", err)
	}
	if err := checkRuleKinds(rules, "混合", whereBody, whereStdout); err != nil {
		t.Fatal(err)
	}
}

// TestJSONQuote 只转义引号、反斜杠和控制字符，<>& 与非 ASCII 原样保留。
func TestJSONQuote(t *testing.T) {
	cases := map[string]string{
		"":                `""`,
		"plain":           `"plain"`,
		`a"b\c`:           `"a\"b\\c"`,
		"<a href=\"x\">&": `"<a href=\"x\">&"`,
		"中文":              `"中文"`,
		"l1\nl2\r\t":      `"l1\nl2\r\t"`,
		"\x00\x07\x1f":    `"\u0000\u0007\u001f"`,
	}
	for in, want := range cases {
		if got := jsonQuote(in); got != want {
			t.Fatalf("jsonQuote(%q) = %s, 期望 %s", in, got, want)
		}
	}
}

// TestSpliceSpans 按升序区间一次性替换，没有区间时原样返回。
func TestSpliceSpans(t *testing.T) {
	text := []byte("0123456789")
	got := spliceSpans(text, []valueSpan{{1, 3}, {5, 5}, {8, 10}}, []string{"AA", "-", ""})
	if string(got) != "0AA34-567" {
		t.Fatalf("got %q", got)
	}
	if got := spliceSpans(text, nil, nil); string(got) != "0123456789" {
		t.Fatalf("无区间: %q", got)
	}
}
