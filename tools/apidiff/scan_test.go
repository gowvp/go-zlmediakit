package apidiff

import (
	"slices"
	"strings"
	"testing"
)

// codeOnly 把源码里非代码的字节换成空格，只留下「代码」，方便断言注释和字符串被正确识别。
func codeOnly(src string) string {
	kinds := classifyBytes(src)
	out := []byte(src)
	for i, k := range kinds {
		if k != byteCode {
			out[i] = ' '
		}
	}
	return string(out)
}

// blank 返回 n 个空格，用来写「被识别成非代码的那一段」。
func blank(n int) string { return strings.Repeat(" ", n) }

// TestClassifyBytes_literalsAndComments 验证注释、普通字符串、转义引号、字符字面量、原始字符串都被识别，代码部分原样保留。
func TestClassifyBytes_literalsAndComments(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"行注释", "a // b { c\nd", "a " + blank(8) + "\nd"},
		{"块注释", "a /* b { */ c", "a " + blank(9) + " c"},
		{"字符串", `a "b { \" c" d`, "a " + blank(10) + " d"},
		{"字符字面量", `a '{' b`, "a " + blank(3) + " b"},
		{"原始字符串", `a R"x(b ) " { )x" c`, "a R" + blank(14) + " c"},
		{"数字分隔符不是字符字面量", "a = 1'000; b = '}';", "a = 1'000; b = " + blank(3) + ";"},
		{"未闭合字符串到行尾结束", "a \"bc\nd", "a " + blank(3) + "\nd"},
		{"未闭合块注释吞到末尾", "a /* b", "a " + blank(4)},
	}
	for _, c := range cases {
		if got := codeOnly(c.src); got != c.want {
			t.Errorf("%s: 代码部分 = %q，期望 %q", c.name, got, c.want)
		}
	}
}

// TestMatchClose 验证括号配对：嵌套、忽略字符串和注释里的括号、不平衡时报错。
func TestMatchClose(t *testing.T) {
	src := `{ a { "}" } /* } */ b }x`
	kinds := classifyBytes(src)
	at, err := matchClose(src, kinds, 0, '{', '}')
	if err != nil || src[at+1:] != "x" {
		t.Fatalf("配对位置 = %d, err = %v", at, err)
	}
	if _, err := matchClose("{ { }", classifyBytes("{ { }"), 0, '{', '}'); err == nil {
		t.Fatal("不平衡的括号应当报错")
	}
}

// TestGuardsByLine 验证条件栈：嵌套、#else 取反、#elif、#endif 弹栈，以及注释和字符串里像指令的行不算。
func TestGuardsByLine(t *testing.T) {
	src := strings.Join([]string{
		"#if A",            // 1
		"x",                // 2: A
		"#ifdef B",         // 3
		"y",                // 4: A && defined(B)
		"#else",            // 5
		"z",                // 6: A && !defined(B)
		"#endif",           // 7
		"#elif C",          // 8
		"w",                // 9: !A && C
		"#else",            // 10
		"v",                // 11: !A && !C
		"#endif//A",        // 12
		"u",                // 13: 无条件
		"// #if NOPE",      // 14
		`s = "#if NOPE2";`, // 15
		"t",                // 16: 无条件
	}, "\n")
	got := guardsByLine(src, classifyBytes(src))
	want := map[int]string{
		2: "A", 4: "A && defined(B)", 6: "A && !defined(B)", 9: "!A && C", 11: "!A && !C",
		13: "", 14: "", 15: "", 16: "",
	}
	for line, guard := range want {
		if got[line-1] != guard {
			t.Errorf("第 %d 行条件 = %q，期望 %q", line, got[line-1], guard)
		}
	}
}

// TestSplitDirective 验证指令拆分：紧贴注释、前后空白、# 与指令名之间有空格。
func TestSplitDirective(t *testing.T) {
	cases := []struct{ line, name, rest string }{
		{"#if defined(X)  // 注释", "if", "defined(X)"},
		{"#  ifdef   Y", "ifdef", "Y"},
		{"#endif//ENABLE_X", "endif", ""},
		{"#elif A && /* c */ B", "elif", "A &&"},
		{"#define Z 1", "define", "Z 1"},
	}
	for _, c := range cases {
		name, rest := splitDirective(c.line)
		if name != c.name || rest != c.rest {
			t.Errorf("%q → (%q, %q)，期望 (%q, %q)", c.line, name, rest, c.name, c.rest)
		}
	}
}

// TestNegate 验证条件取反：单个条件加或去感叹号，复合条件加括号。
func TestNegate(t *testing.T) {
	cases := map[string]string{"A": "!A", "!A": "A", "A && B": "!(A && B)", "defined(X)": "!defined(X)"}
	for in, want := range cases {
		if got := negate(in); got != want {
			t.Errorf("negate(%q) = %q，期望 %q", in, got, want)
		}
	}
	if got := negateAll([]string{"A", "B || C"}); got != "!A && !(B || C)" {
		t.Errorf("negateAll = %q", got)
	}
}

// TestKindOfCxxType 验证 C++ 类型到参数类型的换算，认不出的类型按字符串。
func TestKindOfCxxType(t *testing.T) {
	cases := map[string]Kind{
		"int": KindInt, "long long": KindInt, "std::int64_t": KindInt, "uint16_t": KindUint, "unsigned  int": KindUint,
		"size_t": KindUint, "bool": KindBool, "float": KindFloat, "double": KindFloat, "string": KindString, "Json::Value": KindString,
	}
	for in, want := range cases {
		if got := kindOfCxxType(in); got != want {
			t.Errorf("kindOfCxxType(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// TestJoinGuard 验证合并两处注册的条件：相同保留，一处无条件则总是编进去，其余用 || 连接。
func TestJoinGuard(t *testing.T) {
	cases := []struct{ a, b, want string }{
		{"X", "X", "X"}, {"", "X", ""}, {"X", "", ""}, {"X", "Y", "X || Y"}, {"", "", ""},
	}
	for _, c := range cases {
		if got := joinGuard(c.a, c.b); got != c.want {
			t.Errorf("joinGuard(%q, %q) = %q，期望 %q", c.a, c.b, got, c.want)
		}
	}
	if !slices.Equal(QuotedNames(`"a", "b",  "c d"`), []string{"a", "b", "c d"}) {
		t.Error("QuotedNames 应当按出现顺序取出双引号里的名字")
	}
}
