package harness

import (
	"fmt"
	"strings"
	"testing"
)

// headerDiffCase 是一条头比对用例：期望的头、实际的头、预期的全部差异行。
type headerDiffCase struct {
	name   string
	strict bool
	want   []Header
	got    []Header
	out    []string
}

// headerDiffCases 覆盖默认（宽松）口径下头比对的每一类差异：缺少、多出、值不同、重复头，
// 以及头名大小写、头的先后顺序不算差异（ADR-017 第三条：C 级）。
var headerDiffCases = []headerDiffCase{
	{name: "完全相同", want: []Header{{"A", "1"}, {"B", "2"}}, got: []Header{{"A", "1"}, {"B", "2"}}},
	{name: "缺少一个", want: []Header{{"A", "1"}, {"B", "2"}}, got: []Header{{"B", "2"}}, out: []string{"响应头 缺少: A: 1"}},
	{name: "删掉第一个头只报缺少不连累后面", want: []Header{{"Date", "x"}, {"Server", "s"}, {"Connection", "keep-alive"}}, got: []Header{{"Server", "s"}, {"Connection", "keep-alive"}}, out: []string{"响应头 缺少: Date: x"}},
	{name: "多出一个", want: []Header{{"A", "1"}}, got: []Header{{"A", "1"}, {"X-Foo", "bar"}}, out: []string{"响应头 多出: X-Foo: bar"}},
	{name: "值不同", want: []Header{{"Content-Type", "text/html"}}, got: []Header{{"Content-Type", "text/plain"}}, out: []string{`响应头 Content-Type: 期望 "text/html", 实际 "text/plain"`}},
	{name: "重复头里第二个不同", want: []Header{{"Set-Cookie", "a=1"}, {"Set-Cookie", "a=1"}}, got: []Header{{"Set-Cookie", "a=1"}, {"Set-Cookie", "a=2"}}, out: []string{`响应头 Set-Cookie（第 2 个）: 期望 "a=1", 实际 "a=2"`}},
	{name: "重复头实际多一个", want: []Header{{"Set-Cookie", "a=1"}}, got: []Header{{"Set-Cookie", "a=1"}, {"Set-Cookie", "b=2"}}, out: []string{"响应头 多出: Set-Cookie: b=2"}},
	{name: "重复头实际少一个", want: []Header{{"Set-Cookie", "a=1"}, {"Set-Cookie", "b=2"}}, got: []Header{{"Set-Cookie", "a=1"}}, out: []string{"响应头 缺少: Set-Cookie: b=2"}},
	{name: "只改头名大小写通过", want: []Header{{"Content-Type", "a"}}, got: []Header{{"content-type", "a"}}},
	{name: "大小写和值都不同只报值", want: []Header{{"Content-Type", "a"}}, got: []Header{{"content-type", "b"}}, out: []string{`响应头 Content-Type: 期望 "a", 实际 "b"`}},
	{name: "只改头顺序通过", want: []Header{{"A", "1"}, {"B", "2"}, {"C", "3"}}, got: []Header{{"B", "2"}, {"A", "1"}, {"C", "3"}}},
	{name: "缺少加顺序只报缺少", want: []Header{{"A", "1"}, {"B", "2"}, {"C", "3"}}, got: []Header{{"C", "3"}, {"B", "2"}}, out: []string{"响应头 缺少: A: 1"}},
	{name: "缺少多出值不同大小写顺序同时出现只报前三类", want: []Header{{"A", "1"}, {"B", "2"}, {"C", "3"}, {"D", "4"}}, got: []Header{{"d", "4"}, {"C", "x"}, {"B", "2"}, {"E", "5"}}, out: []string{
		"响应头 缺少: A: 1", "响应头 多出: E: 5", `响应头 C: 期望 "3", 实际 "x"`,
	}},
	{name: "同名头大小写不同仍按出现次序配对", want: []Header{{"Set-Cookie", "a=1"}, {"set-cookie", "b=2"}}, got: []Header{{"SET-COOKIE", "a=1"}, {"Set-Cookie", "b=2"}}},
	{name: "同名头次序互换失败", want: []Header{{"Set-Cookie", "a=1"}, {"Set-Cookie", "b=2"}}, got: []Header{{"Set-Cookie", "b=2"}, {"Set-Cookie", "a=1"}}, out: []string{
		`响应头 Set-Cookie（第 1 个）: 期望 "a=1", 实际 "b=2"`, `响应头 Set-Cookie（第 2 个）: 期望 "b=2", 实际 "a=1"`,
	}},
	{name: "同名头次序互换且夹着别的头", want: []Header{{"Set-Cookie", "a=1"}, {"X", "1"}, {"Set-Cookie", "b=2"}}, got: []Header{{"X", "1"}, {"Set-Cookie", "b=2"}, {"Set-Cookie", "a=1"}}, out: []string{
		`响应头 Set-Cookie（第 1 个）: 期望 "a=1", 实际 "b=2"`, `响应头 Set-Cookie（第 2 个）: 期望 "b=2", 实际 "a=1"`,
	}},
	{name: "两边都为空", want: nil, got: []Header{}},
	{name: "期望为空实际有头", want: nil, got: []Header{{"A", "1"}}, out: []string{"响应头 多出: A: 1"}},
	{name: "期望有头实际为空", want: []Header{{"A", "1"}}, got: nil, out: []string{"响应头 缺少: A: 1"}},

	// 严格开关打开：头名大小写和先后顺序也比较，报告文字沿用旧格式。
	{name: "严格-完全相同通过", strict: true, want: []Header{{"A", "1"}, {"B", "2"}}, got: []Header{{"A", "1"}, {"B", "2"}}},
	{name: "严格-名称大小写不同", strict: true, want: []Header{{"Content-Type", "a"}}, got: []Header{{"content-type", "a"}}, out: []string{`响应头 名称大小写不同: 期望 "Content-Type", 实际 "content-type"`}},
	{name: "严格-大小写和值都不同", strict: true, want: []Header{{"Content-Type", "a"}}, got: []Header{{"content-type", "b"}}, out: []string{`响应头 Content-Type: 期望 "a", 实际 "b"`, `响应头 名称大小写不同: 期望 "Content-Type", 实际 "content-type"`}},
	{name: "严格-顺序不同", strict: true, want: []Header{{"A", "1"}, {"B", "2"}, {"C", "3"}}, got: []Header{{"B", "2"}, {"A", "1"}, {"C", "3"}}, out: []string{"响应头 顺序不同: 期望 [A B C], 实际 [B A C]"}},
	{name: "严格-缺少加顺序只比配上的", strict: true, want: []Header{{"A", "1"}, {"B", "2"}, {"C", "3"}}, got: []Header{{"C", "3"}, {"B", "2"}}, out: []string{"响应头 缺少: A: 1", "响应头 顺序不同: 期望 [B C], 实际 [C B]"}},
	{name: "严格-缺少多出值不同大小写顺序同时出现", strict: true, want: []Header{{"A", "1"}, {"B", "2"}, {"C", "3"}, {"D", "4"}}, got: []Header{{"d", "4"}, {"C", "x"}, {"B", "2"}, {"E", "5"}}, out: []string{
		"响应头 缺少: A: 1", "响应头 多出: E: 5", `响应头 C: 期望 "3", 实际 "x"`, `响应头 名称大小写不同: 期望 "D", 实际 "d"`, "响应头 顺序不同: 期望 [B C D], 实际 [d C B]",
	}},
	{name: "严格-两边都为空", strict: true, want: nil, got: nil},
	{name: "严格-期望为空实际有头", strict: true, want: nil, got: []Header{{"A", "1"}}, out: []string{"响应头 多出: A: 1"}},
}

// TestDiffHeaders 头比对的每一行差异逐字核对。
func TestDiffHeaders(t *testing.T) {
	for _, tc := range headerDiffCases {
		t.Run(tc.name, func(t *testing.T) {
			got := diffHeaders("响应头", tc.want, tc.got, tc.strict)
			if strings.Join(got, "\n") != strings.Join(tc.out, "\n") {
				t.Fatalf("差异不符\n期望:\n%s\n实际:\n%s", strings.Join(tc.out, "\n"), strings.Join(got, "\n"))
			}
		})
	}
}

// TestDiffHeaders_requestLabel 标签用调用方给的“请求头”。
func TestDiffHeaders_requestLabel(t *testing.T) {
	got := diffHeaders("请求头", []Header{{"A", "1"}}, nil, false)
	if len(got) != 1 || got[0] != "请求头 缺少: A: 1" {
		t.Fatalf("%q", got)
	}
}

// bodyDiffCase 是一条内容比对用例。
type bodyDiffCase struct {
	name string
	want string
	got  string
	out  []string
}

// longLine 返回由 n 个 ch 组成的字符串。
func longLine(ch string, n int) string { return strings.Repeat(ch, n) }

// bodyDiffCases 覆盖内容比对：JSON 路径差异、数字原文、类型不同、排版差异、文本行列、前缀、截断、二进制。
var bodyDiffCases = []bodyDiffCase{
	{name: "完全相同", want: `{"a":1}`, got: `{"a":1}`},
	{name: "都为空", want: "", got: ""},
	{name: "JSON值不同带路径", want: `{"code":0,"data":[{"http.port":"8080"}]}`, got: `{"code":0,"data":[{"http.port":"9090"}]}`, out: []string{`响应体 data[0]["http.port"]: 期望 "8080", 实际 "9090"`}},
	{name: "缺键和多键按键名排序", want: `{"a":1,"b":2}`, got: `{"a":1,"c":3}`, out: []string{"响应体 缺少键: b", "响应体 多出键: c"}},
	{name: "嵌套里缺键", want: `{"data":[{"x":1},{"x":2},{"name":"n","x":3}]}`, got: `{"data":[{"x":1},{"x":2},{"x":3}]}`, out: []string{"响应体 data[2] 缺少键: name"}},
	{name: "数组长度不同并继续比公共部分", want: `{"data":[1,2,3]}`, got: `{"data":[1,9]}`, out: []string{"响应体 data 数组长度不同: 期望 3, 实际 2", "响应体 data[1]: 期望 2, 实际 9"}},
	{name: "数字保留原文", want: `{"a":1.0}`, got: `{"a":1}`, out: []string{"响应体 a: 期望 1.0, 实际 1"}},
	{name: "字符串和数字不同", want: `{"a":1}`, got: `{"a":"1"}`, out: []string{`响应体 a: 期望 1, 实际 "1"`}},
	{name: "布尔与null", want: `{"a":true,"b":null}`, got: `{"a":false,"b":0}`, out: []string{"响应体 a: 期望 true, 实际 false", "响应体 b: 期望 null, 实际 0"}},
	{name: "根上对象变数组", want: `{"a":1}`, got: `[1]`, out: []string{`响应体: 期望 {"a":1}, 实际 [1]`}},
	{name: "根上标量不同", want: `1`, got: `2`, out: []string{"响应体: 期望 1, 实际 2"}},
	{name: "对象变标量", want: `{"o":{"a":1}}`, got: `{"o":"x"}`, out: []string{`响应体 o: 期望 {"a":1}, 实际 "x"`}},
	{name: "键名含空格和点用方括号", want: `{"a b":{"c.d":1}}`, got: `{"a b":{"c.d":2}}`, out: []string{`响应体 ["a b"]["c.d"]: 期望 1, 实际 2`}},
	{name: "值里的小于号不转义", want: `{"a":"<b>&"}`, got: `{"a":"<c>&"}`, out: []string{`响应体 a: 期望 "<b>&", 实际 "<c>&"`}},
	{name: "只有排版不同", want: "{\n\t\"a\" : 1\n}\n", got: `{"a":1}`, out: []string{"响应体 排版差异: 第 1 行第 2 列起不同: 期望 \"{\", 实际 \"{\\\"a\\\":1}\""}},
	{name: "缩进用空格代替制表符", want: "{\n\t\"a\" : 1\n}\n", got: "{\n    \"a\" : 1\n}\n", out: []string{"响应体 排版差异: 第 2 行第 1 列起不同: 期望 \"\\t\\\"a\\\" : 1\", 实际 \"    \\\"a\\\" : 1\""}},
	{name: "文本第二行不同", want: "hello\nworld", got: "hello\nWorld", out: []string{`响应体 第 2 行第 1 列起不同: 期望 "world", 实际 "World"`}},
	{name: "文本行内第三列不同", want: "abc", got: "abd", out: []string{`响应体 第 1 行第 3 列起不同: 期望 "abc", 实际 "abd"`}},
	{name: "期望是实际的前缀", want: "a\n", got: "a\nb", out: []string{`响应体 第 2 行第 1 列起不同: 期望 ""（内容到此结束）, 实际 "b"`}},
	{name: "实际是期望的前缀", want: "abc", got: "ab", out: []string{`响应体 第 1 行第 3 列起不同: 期望 "abc", 实际 "ab"（内容到此结束）`}},
	{name: "期望为空", want: "", got: "x", out: []string{`响应体 第 1 行第 1 列起不同: 期望 ""（内容到此结束）, 实际 "x"`}},
	{name: "实际为空", want: "x", got: "", out: []string{`响应体 第 1 行第 1 列起不同: 期望 "x", 实际 ""（内容到此结束）`}},
	{name: "一边是JSON一边不是", want: `{"a":1}`, got: `<html>`, out: []string{"响应体 第 1 行第 1 列起不同: 期望 \"{\\\"a\\\":1}\", 实际 \"<html>\""}},
	{name: "JSON后面多出内容当文本比", want: `{"a":1}`, got: `{"a":1} x`, out: []string{"响应体 第 1 行第 8 列起不同: 期望 \"{\\\"a\\\":1}\"（内容到此结束）, 实际 \"{\\\"a\\\":1} x\""}},
	{name: "二进制内容用转义显示", want: "\xff", got: "\xfe", out: []string{`响应体 第 1 行第 1 列起不同: 期望 "\xff", 实际 "\xfe"`}},
	{name: "超长的行截成八十个字符加省略号", want: longLine("x", 90) + "a", got: longLine("x", 90) + "b", out: []string{
		fmt.Sprintf("响应体 第 1 行第 91 列起不同: 期望 %q, 实际 %q", longLine("x", 80)+"…", longLine("x", 80)+"…"),
	}},
	{name: "截断按字符不按字节", want: longLine("中", 100) + "a", got: longLine("中", 100) + "b", out: []string{
		fmt.Sprintf("响应体 第 1 行第 301 列起不同: 期望 %q, 实际 %q", longLine("中", 80)+"…", longLine("中", 80)+"…"),
	}},
	{name: "正好八十个字符不截断", want: longLine("x", 79) + "a", got: longLine("x", 79) + "b", out: []string{
		fmt.Sprintf("响应体 第 1 行第 80 列起不同: 期望 %q, 实际 %q", longLine("x", 79)+"a", longLine("x", 79)+"b"),
	}},
}

// TestDiffBody 内容比对的每一行差异逐字核对。
func TestDiffBody(t *testing.T) {
	for _, tc := range bodyDiffCases {
		t.Run(tc.name, func(t *testing.T) {
			got := diffBody("响应体", []byte(tc.want), []byte(tc.got))
			if strings.Join(got, "\n") != strings.Join(tc.out, "\n") {
				t.Fatalf("差异不符\n期望:\n%s\n实际:\n%s", strings.Join(tc.out, "\n"), strings.Join(got, "\n"))
			}
		})
	}
}

// TestChildKeyPath_producesParsablePaths 差异信息里的路径必须能被规则的路径解析器读懂，
// 这样审查者可以把它原样抄进规则里。
func TestChildKeyPath_producesParsablePaths(t *testing.T) {
	for _, key := range []string{"a", "http.port", "a b", "中文", "a-b_c", "x\"y", "", "[0]", "back\\slash"} {
		path := childKeyPath(childKeyPath("", "root"), key)
		segs, err := parseJSONPath(path)
		if err != nil {
			t.Fatalf("键 %q 生成的路径 %q 解析失败: %v", key, path, err)
		}
		if last := segs[len(segs)-1]; last.kind != segKey || last.key != key {
			t.Fatalf("键 %q 生成的路径 %q 解析成了 %+v", key, path, last)
		}
	}
}

// TestDiffBody_nilAndEmptyEqual nil 与空切片都表示空内容，互相比较没有差异。
func TestDiffBody_nilAndEmptyEqual(t *testing.T) {
	if got := diffBody("响应体", nil, []byte{}); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}

// httpPair 构造一对只有状态码和体不同的 http 观测，供分组格式化用例复用。
func httpPair(method, target string, status int, reason, body string) httpObs {
	return httpObs{
		req:  encodedHTTPReq{method: method, target: target, version: "HTTP/1.1", headers: []Header{{"Host", "{{host}}"}}},
		resp: encodedHTTPResp{version: "HTTP/1.1", status: status, reason: reason, headers: []Header{{"Content-Type", "text/html"}}, body: []byte(body)},
	}
}

// fullReportWant 是“全部种类的差异”报告里的金样观测：http、hook、cli、file 各一条，外加一条实际里没有的 hook。
func fullReportWant() []observation {
	return []observation{
		httpObs{
			req: encodedHTTPReq{method: "GET", target: "/not_exist_path", version: "HTTP/1.1", headers: []Header{{"Host", "{{host}}"}}},
			resp: encodedHTTPResp{
				version: "HTTP/1.1", status: 404, reason: "Not Found",
				headers: []Header{{"Server", "ZLMediaKit"}, {"Content-Type", "text/html"}}, body: []byte(`{"data":[{"p":"8080"}]}`),
			},
		},
		hookObs{path: "/index/hook/on_publish", index: 1, req: encodedHTTPReq{method: "POST", target: "/index/hook/on_publish", version: "HTTP/1.1", headers: []Header{}, body: []byte("a")}},
		cliObs{args: []string{"--help"}, exit: 1, stdout: []byte("l1\nl2\n"), stderr: []byte("")},
		fileObs{path: "/opt/media/conf/config.ini", exists: true, size: 5, sha256: "aa", content: []byte("ab\ncd")},
		hookObs{path: "/index/hook/on_x", index: 1},
	}
}

// fullReportGot 是和 fullReportWant 逐项不同的实际观测，少最后一条。
func fullReportGot() []observation {
	return []observation{
		httpObs{
			req: encodedHTTPReq{method: "GET", target: "/not_exist_path", version: "HTTP/1.1", headers: []Header{{"Host", "{{host}}"}}},
			resp: encodedHTTPResp{
				version: "HTTP/1.0", status: 404, reason: "Not Found",
				headers: []Header{{"Content-Type", "text/plain"}, {"X-Foo", "bar"}}, body: []byte(`{"data":[{"p":"9090"}]}`),
			},
		},
		hookObs{path: "/index/hook/on_publish", index: 1, req: encodedHTTPReq{method: "POST", target: "/index/hook/on_publish", version: "HTTP/1.0", headers: []Header{}, body: []byte("b")}},
		cliObs{args: []string{"--help"}, exit: 0, stdout: []byte("l1\nL2\n"), stderr: []byte("x")},
		fileObs{path: "/opt/media/conf/config.ini", exists: false},
	}
}

// fullReportExpect 是 fullReportWant 与 fullReportGot 比对后应当得到的完整报告。
const fullReportExpect = "观测条数: 期望 5, 实际 4\n" +
	"  缺少 #5 hook /index/hook/on_x\n" +
	"观测 #1 http GET /not_exist_path\n" +
	"  状态行: 期望 \"HTTP/1.1 404 Not Found\", 实际 \"HTTP/1.0 404 Not Found\"\n" +
	"  响应头 缺少: Server: ZLMediaKit\n" +
	"  响应头 多出: X-Foo: bar\n" +
	"  响应头 Content-Type: 期望 \"text/html\", 实际 \"text/plain\"\n" +
	"  响应体 data[0].p: 期望 \"8080\", 实际 \"9090\"\n" +
	"观测 #2 hook /index/hook/on_publish\n" +
	"  请求行: 期望 \"POST /index/hook/on_publish HTTP/1.1\", 实际 \"POST /index/hook/on_publish HTTP/1.0\"\n" +
	"  请求体 第 1 行第 1 列起不同: 期望 \"a\", 实际 \"b\"\n" +
	"观测 #3 cli [--help]\n" +
	"  退出码: 期望 1, 实际 0\n" +
	"  stdout 第 2 行第 1 列起不同: 期望 \"l2\", 实际 \"L2\"\n" +
	"  stderr 第 1 行第 1 列起不同: 期望 \"\"（内容到此结束）, 实际 \"x\"\n" +
	"观测 #4 file /opt/media/conf/config.ini\n" +
	"  存在: 期望 true, 实际 false\n" +
	"  大小: 期望 5, 实际 0\n" +
	"  sha256: 期望 \"aa\", 实际 \"\"\n" +
	"  内容 第 1 行第 1 列起不同: 期望 \"ab\", 实际 \"\"（内容到此结束）"

// TestDiffObservations_fullReport 把全部种类的差异放进一份报告，整段输出逐字核对，覆盖 B7 要求的每一类信息。
func TestDiffObservations_fullReport(t *testing.T) {
	groups := diffObservations(fullReportWant(), fullReportGot(), diffOptions{})
	if text := formatDiff(groups); text != fullReportExpect {
		t.Fatalf("报告不符\n期望:\n%s\n实际:\n%s", fullReportExpect, text)
	}
	if total := diffCount(groups); total != 15 {
		t.Fatalf("差异总数 %d，期望 15", total)
	}
}

// TestDiffObservations_kindMismatch 同一位置种类不同时只报一行，不再比内容。
func TestDiffObservations_kindMismatch(t *testing.T) {
	want := []observation{hookObs{path: "/p", index: 1}}
	got := []observation{httpPair("GET", "/", 200, "OK", "")}
	groups := diffObservations(want, got, diffOptions{})
	text, total := formatDiff(groups), diffCount(groups)
	if text != `观测 #1 种类: 期望 "hook", 实际 "http"` || total != 1 {
		t.Fatalf("%q %d", text, total)
	}
}

// TestDiffObservations_extraObservations 实际比金样多时列出多出来的那几条。
func TestDiffObservations_extraObservations(t *testing.T) {
	a := httpPair("GET", "/a", 200, "OK", "x")
	groups := diffObservations([]observation{a}, []observation{a, cliObs{args: []string{"-v"}}, fileObs{path: "/f"}}, diffOptions{})
	text, total := formatDiff(groups), diffCount(groups)
	const expect = "观测条数: 期望 1, 实际 3\n  多出 #2 cli [-v]\n  多出 #3 file /f"
	if text != expect || total != 2 {
		t.Fatalf("%q %d", text, total)
	}
}

// TestDiffObservations_httpFields http 观测里除响应外的字段：请求、分块标志、连接编号都要比，note 不比（标题里只显示期望一侧的 note）。
func TestDiffObservations_httpFields(t *testing.T) {
	want := httpPair("GET", "/a", 200, "OK", "x")
	want.note = "说明甲"
	got := httpPair("POST", "/b", 200, "OK", "x")
	got.note = "说明乙"
	got.resp.chunked = true
	got.conn, got.connSeq = 1, 2
	text := formatDiff(diffObservations([]observation{want}, []observation{got}, diffOptions{}))
	const expect = "观测 #1 http GET /a（说明甲）\n" +
		"  分块传输: 期望 false, 实际 true\n" +
		"  请求行: 期望 \"GET /a HTTP/1.1\", 实际 \"POST /b HTTP/1.1\"\n" +
		"  连接编号: 期望 0, 实际 1\n" +
		"  连接内请求序号: 期望 0, 实际 2"
	if text != expect {
		t.Fatalf("报告不符\n期望:\n%s\n实际:\n%s", expect, text)
	}
}

// TestDiffObservations_hookAndFileKeys hook 的路径与序号、文件路径是观测的键，差异要报出来。
func TestDiffObservations_hookAndFileKeys(t *testing.T) {
	text := formatDiff(diffObservations(
		[]observation{hookObs{path: "/a", index: 1}, fileObs{path: "/x"}, cliObs{args: []string{"-v"}}},
		[]observation{hookObs{path: "/b", index: 2}, fileObs{path: "/y"}, cliObs{args: []string{"-t", "4"}}},
		diffOptions{},
	))
	const expect = "观测 #1 hook /a\n" +
		"  路径: 期望 \"/a\", 实际 \"/b\"\n" +
		"  序号: 期望 1, 实际 2\n" +
		"观测 #2 file /x\n" +
		"  路径: 期望 \"/x\", 实际 \"/y\"\n" +
		"观测 #3 cli [-v]\n" +
		"  参数: 期望 [-v], 实际 [-t 4]"
	if text != expect {
		t.Fatalf("报告不符\n期望:\n%s\n实际:\n%s", expect, text)
	}
}

// TestDiffObservations_identical 完全相同时没有差异组，note 不参与比较。
func TestDiffObservations_identical(t *testing.T) {
	a := httpPair("GET", "/a", 200, "OK", "x")
	b := a
	b.note = "不同的说明"
	if groups := diffObservations([]observation{a}, []observation{b}, diffOptions{}); len(groups) != 0 {
		t.Fatalf("%+v", groups)
	}
	if groups := diffObservations(nil, nil, diffOptions{}); len(groups) != 0 {
		t.Fatalf("%+v", groups)
	}
}

// manyKeyDiff 构造一个有 n 个键的 JSON 对象，每个键的值都带上 tag，用来制造 n 条差异。
func manyKeyDiff(n int, tag string) []byte {
	var b strings.Builder
	b.WriteString("{")
	for i := range n {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `"k%02d":"%s"`, i, tag)
	}
	b.WriteString("}")
	return []byte(b.String())
}

// TestFormatDiff_capsAtThirtyEntries 超过 30 条差异时只打印前 30 条，并写明其余条数。
func TestFormatDiff_capsAtThirtyEntries(t *testing.T) {
	want := []observation{httpObs{resp: encodedHTTPResp{status: 200, body: manyKeyDiff(45, "a")}}}
	got := []observation{httpObs{resp: encodedHTTPResp{status: 200, body: manyKeyDiff(45, "b")}}}
	groups := diffObservations(want, got, diffOptions{})
	text, total := formatDiff(groups), diffCount(groups)
	lines := strings.Split(text, "\n")
	if total != 45 || len(lines) != 1+30+1 {
		t.Fatalf("总数 %d，行数 %d\n%s", total, len(lines), text)
	}
	if lines[1] != `  响应体 k00: 期望 "a", 实际 "b"` || lines[30] != `  响应体 k29: 期望 "a", 实际 "b"` {
		t.Fatalf("首尾行不对: %q %q", lines[1], lines[30])
	}
	if lines[31] != "（其余 15 条已省略）" {
		t.Fatalf("省略说明不对: %q", lines[31])
	}
}

// TestFormatDiff_boundary 正好 30 条不写省略说明，31 条写“其余 1 条”。
func TestFormatDiff_boundary(t *testing.T) {
	for _, tc := range []struct {
		n       int
		omitted string
	}{{30, ""}, {31, "（其余 1 条已省略）"}} {
		want := []observation{httpObs{resp: encodedHTTPResp{status: 200, body: manyKeyDiff(tc.n, "a")}}}
		got := []observation{httpObs{resp: encodedHTTPResp{status: 200, body: manyKeyDiff(tc.n, "b")}}}
		groups := diffObservations(want, got, diffOptions{})
		text, total := formatDiff(groups), diffCount(groups)
		last := text[strings.LastIndex(text, "\n")+1:]
		if total != tc.n {
			t.Fatalf("n=%d 总数 %d", tc.n, total)
		}
		if (tc.omitted == "") == strings.HasPrefix(last, "（其余") || (tc.omitted != "" && last != tc.omitted) {
			t.Fatalf("n=%d 末行 %q", tc.n, last)
		}
	}
}

// TestFormatDiff_capAcrossGroups 预算在多个观测之间共用：第二个观测只打印剩下的名额，没有名额的观测整组省略。
func TestFormatDiff_capAcrossGroups(t *testing.T) {
	mk := func(tag string) []observation {
		return []observation{
			httpObs{resp: encodedHTTPResp{status: 200, body: manyKeyDiff(28, tag)}},
			httpObs{resp: encodedHTTPResp{status: 200, body: manyKeyDiff(5, tag)}},
			cliObs{args: []string{"-v"}, exit: 0},
		}
	}
	want := mk("a")
	got := mk("b")
	got[2] = cliObs{args: []string{"-v"}, exit: 1}
	groups := diffObservations(want, got, diffOptions{})
	text, total := formatDiff(groups), diffCount(groups)
	lines := strings.Split(text, "\n")
	if total != 34 {
		t.Fatalf("总数 %d", total)
	}
	if lines[len(lines)-1] != "（其余 4 条已省略）" {
		t.Fatalf("末行 %q\n%s", lines[len(lines)-1], text)
	}
	if strings.Contains(text, "观测 #3") {
		t.Fatalf("没有名额的观测不应出现\n%s", text)
	}
	if !strings.Contains(text, "观测 #2 http") {
		t.Fatalf("第二个观测应当部分打印\n%s", text)
	}
}

// TestFormatDiff_headerOnlyGroupCountsAsOne 只有标题没有明细的组（种类不同）算一条差异。
func TestFormatDiff_headerOnlyGroupCountsAsOne(t *testing.T) {
	groups := []diffGroup{{header: "标题一"}, {header: "标题二", lines: []string{"a", "b"}}}
	text, total := formatDiff(groups), diffCount(groups)
	if text != "标题一\n标题二\n  a\n  b" || total != 3 {
		t.Fatalf("%q %d", text, total)
	}
}

// headerObs 构造一条只带响应头的 http 观测，用来测头口径在观测层的传递。
func headerObs(headers ...Header) observation {
	return httpObs{req: encodedHTTPReq{method: "GET", target: "/", version: "HTTP/1.1"}, resp: encodedHTTPResp{version: "HTTP/1.1", status: 200, reason: "OK", headers: headers}}
}

// TestDiffObservations_strictHeaders 同一对观测：默认口径下头名大小写、顺序不同没有差异，
// 严格口径下两类差异都报出来；两种口径对头的值、缺少、多出的判断一致。
func TestDiffObservations_strictHeaders(t *testing.T) {
	want := headerObs(Header{"Content-Type", "a"}, Header{"Server", "s"})
	got := headerObs(Header{"server", "s"}, Header{"Content-Type", "a"})
	if groups := diffObservations([]observation{want}, []observation{got}, diffOptions{}); len(groups) != 0 {
		t.Fatalf("默认口径不应有差异: %s", formatDiff(groups))
	}
	groups := diffObservations([]observation{want}, []observation{got}, diffOptions{StrictHeaders: true})
	const expect = "观测 #1 http GET /\n" +
		"  响应头 名称大小写不同: 期望 \"Server\", 实际 \"server\"\n" +
		"  响应头 顺序不同: 期望 [Content-Type Server], 实际 [server Content-Type]"
	if text := formatDiff(groups); text != expect {
		t.Fatalf("严格口径报告不符\n期望:\n%s\n实际:\n%s", expect, text)
	}
	missing := headerObs(Header{"Content-Type", "a"})
	for _, strict := range []bool{false, true} {
		text := formatDiff(diffObservations([]observation{want}, []observation{missing}, diffOptions{StrictHeaders: strict}))
		if !strings.Contains(text, "响应头 缺少: Server: s") {
			t.Fatalf("strict=%v 应报缺少:\n%s", strict, text)
		}
	}
}

// TestDiffObservations_ignoreStatusReason 状态文字不同时默认报差异；打开 IgnoreStatusReason 后只比状态码，
// 状态码不同仍然报出来。
func TestDiffObservations_ignoreStatusReason(t *testing.T) {
	want := headerObs()
	g := headerObs().(httpObs)
	g.resp.reason = "Other"
	var got observation = g
	if groups := diffObservations([]observation{want}, []observation{got}, diffOptions{}); len(groups) == 0 {
		t.Fatal("默认口径应报状态文字差异")
	}
	if groups := diffObservations([]observation{want}, []observation{got}, diffOptions{IgnoreStatusReason: true}); len(groups) != 0 {
		t.Fatalf("忽略状态文字后不应有差异: %s", formatDiff(groups))
	}
	g.resp.status = 500
	got = g
	if groups := diffObservations([]observation{want}, []observation{got}, diffOptions{IgnoreStatusReason: true}); len(groups) == 0 {
		t.Fatal("状态码不同仍应报差异")
	}
}
