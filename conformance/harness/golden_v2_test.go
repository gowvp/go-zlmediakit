package harness

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// sampleObservations 返回覆盖全部观测种类和边界取值的样例：空体、二进制体、含 <>& 的体、
// 退出码 0、文件不存在、文件内容为空、长连接编号。
func sampleObservations() []observation {
	return []observation{
		httpObs{
			note: "说明一句",
			req: encodedHTTPReq{
				method: "POST", target: "/index/api/x?a=1&b=<2>", version: "HTTP/1.1",
				headers: []Header{{"Host", "{{host}}"}, {"Content-Length", "5"}}, body: []byte("a=<&>"),
			},
			resp: encodedHTTPResp{
				version: "HTTP/1.1", reason: "OK", status: 200,
				headers: []Header{{"Content-Type", "text/html"}, {"Set-Cookie", "a=1"}, {"Set-Cookie", "b=2"}},
				chunked: true, body: []byte("<html>&nbsp;中文\n</html>"),
			},
			conn: 2, connSeq: 3,
		},
		httpObs{
			req:  encodedHTTPReq{method: "GET", target: "/", version: "HTTP/1.1", headers: []Header{}},
			resp: encodedHTTPResp{version: "HTTP/1.0", reason: "", status: 204, headers: []Header{}},
		},
		httpObs{
			req:  encodedHTTPReq{method: rawRequestMethod, headers: []Header{}, body: []byte("GET / HTTP/1.1\r\n\r\n")},
			resp: encodedHTTPResp{version: "HTTP/1.1", reason: "OK", status: 200, headers: []Header{}, body: []byte{0xff, 0xfe, 0x00, 0x80}},
		},
		hookObs{path: "/index/hook/on_publish", index: 2, req: encodedHTTPReq{
			method: "POST", target: "/index/hook/on_publish", version: "HTTP/1.1",
			headers: []Header{{"Accept", "*/*"}}, body: []byte(`{"app":"live"}`),
		}},
		cliObs{args: []string{"-v"}, exit: 0, stdout: []byte("ok\n")},
		cliObs{args: []string{}, exit: 2, stdout: []byte{0xc3, 0x28}, stderr: []byte("bad option\n")},
		fileObs{path: "/opt/media/conf/missing.ini"},
		fileObs{
			note: "空文件", path: "/opt/media/conf/empty.ini", exists: true, size: 0,
			sha256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		},
		fileObs{path: "/opt/media/conf/config.ini", exists: true, size: 7, sha256: "abc", content: []byte("[a]\nb=1\n")},
	}
}

// goldenExact 是一份固定的金样，用来逐字节钉住写出格式：制表符缩进、键顺序、不转义 <>&、
// 退出码 0 与 exists:false 必须写出、响应里没有 method/target、请求里没有 status/reason。
const goldenExact = "{\n" +
	"\t\"spec_version\": 2,\n" +
	"\t\"observations\": [\n" +
	"\t\t{\n" +
	"\t\t\t\"kind\": \"http\",\n" +
	"\t\t\t\"request\": {\n" +
	"\t\t\t\t\"method\": \"GET\",\n" +
	"\t\t\t\t\"target\": \"/a?x=<1>&y=2\",\n" +
	"\t\t\t\t\"version\": \"HTTP/1.1\",\n" +
	"\t\t\t\t\"headers\": [\n" +
	"\t\t\t\t\t{\n" +
	"\t\t\t\t\t\t\"name\": \"Host\",\n" +
	"\t\t\t\t\t\t\"value\": \"{{host}}\"\n" +
	"\t\t\t\t\t}\n" +
	"\t\t\t\t]\n" +
	"\t\t\t},\n" +
	"\t\t\t\"response\": {\n" +
	"\t\t\t\t\"version\": \"HTTP/1.1\",\n" +
	"\t\t\t\t\"status\": 404,\n" +
	"\t\t\t\t\"reason\": \"Not Found\",\n" +
	"\t\t\t\t\"headers\": [],\n" +
	"\t\t\t\t\"body_text\": \"<html>&</html>\"\n" +
	"\t\t\t}\n" +
	"\t\t},\n" +
	"\t\t{\n" +
	"\t\t\t\"kind\": \"cli\",\n" +
	"\t\t\t\"args\": [\n" +
	"\t\t\t\t\"-v\"\n" +
	"\t\t\t],\n" +
	"\t\t\t\"exit_code\": 0\n" +
	"\t\t},\n" +
	"\t\t{\n" +
	"\t\t\t\"kind\": \"file\",\n" +
	"\t\t\t\"remote_path\": \"/opt/media/x\",\n" +
	"\t\t\t\"exists\": false\n" +
	"\t\t},\n" +
	"\t\t{\n" +
	"\t\t\t\"kind\": \"hook\",\n" +
	"\t\t\t\"path\": \"/index/hook/on_x\",\n" +
	"\t\t\t\"index\": 1,\n" +
	"\t\t\t\"request\": {\n" +
	"\t\t\t\t\"method\": \"POST\",\n" +
	"\t\t\t\t\"target\": \"/index/hook/on_x\",\n" +
	"\t\t\t\t\"version\": \"HTTP/1.1\",\n" +
	"\t\t\t\t\"headers\": []\n" +
	"\t\t\t}\n" +
	"\t\t}\n" +
	"\t]\n" +
	"}\n"

// exactObservations 是 goldenExact 对应的观测列表。
func exactObservations() []observation {
	return []observation{
		httpObs{
			req:  encodedHTTPReq{method: "GET", target: "/a?x=<1>&y=2", version: "HTTP/1.1", headers: []Header{{"Host", "{{host}}"}}},
			resp: encodedHTTPResp{version: "HTTP/1.1", status: 404, reason: "Not Found", headers: []Header{}, body: []byte("<html>&</html>")},
		},
		cliObs{args: []string{"-v"}, exit: 0},
		fileObs{path: "/opt/media/x"},
		hookObs{path: "/index/hook/on_x", index: 1, req: encodedHTTPReq{method: "POST", target: "/index/hook/on_x", version: "HTTP/1.1", headers: []Header{}}},
	}
}

// TestWriteGoldenV2_exactText 写出的金样逐字节等于预期文本：格式、键顺序和必写字段都被钉住。
func TestWriteGoldenV2_exactText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "g.json")
	if err := writeGoldenV2(path, exactObservations()); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != goldenExact {
		t.Fatalf("金样文本不符\n期望:\n%s\n实际:\n%s", goldenExact, got)
	}
	if strings.Contains(string(got), `\u003c`) || strings.Contains(string(got), `\u0026`) {
		t.Fatal("金样里不应出现 HTML 转义")
	}
}

// TestLoadGoldenV2_exactText 固定文本读回来再写出，和原文逐字节相同，并且观测和预期没有差异。
func TestLoadGoldenV2_exactText(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.json")
	if err := os.WriteFile(in, []byte(goldenExact), 0o644); err != nil {
		t.Fatal(err)
	}
	obs, err := loadGoldenV2(in)
	if err != nil {
		t.Fatal(err)
	}
	if groups := diffObservations(exactObservations(), obs, diffOptions{}); len(groups) != 0 {
		t.Fatalf("读回的观测与预期不同:\n%s", formatDiff(groups))
	}
	out := filepath.Join(dir, "out.json")
	if err := writeGoldenV2(out, obs); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(out); err != nil || string(got) != goldenExact {
		t.Fatalf("再次写出与原文不同: %v\n%s", err, got)
	}
}

// TestGoldenV2_roundTripAllKinds 全部观测种类（含空体、二进制体、含 <>&、conn 编号、note）写出读回再写出，
// 两次文件逐字节相同，并且读回的观测与原观测比对无差异。
func TestGoldenV2_roundTripAllKinds(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first.json")
	want := sampleObservations()
	if err := writeGoldenV2(first, want); err != nil {
		t.Fatal(err)
	}
	got, err := loadGoldenV2(first)
	if err != nil {
		t.Fatal(err)
	}
	if groups := diffObservations(want, got, diffOptions{}); len(groups) != 0 {
		t.Fatalf("读回的观测与原观测不同:\n%s", formatDiff(groups))
	}
	second := filepath.Join(dir, "second.json")
	if err := writeGoldenV2(second, got); err != nil {
		t.Fatal(err)
	}
	a, errA := os.ReadFile(first)
	b, errB := os.ReadFile(second)
	if errA != nil || errB != nil || string(a) != string(b) {
		t.Fatalf("两次写出不同: %v %v\n%s\n%s", errA, errB, a, b)
	}
	if got[0].(httpObs).note != "说明一句" || got[7].(fileObs).note != "空文件" || got[0].(httpObs).conn != 2 || got[0].(httpObs).connSeq != 3 {
		t.Fatalf("note 或 conn 没有保留: %+v", got[0])
	}
}

// TestWriteGoldenV2_binaryUsesBase64 非 UTF-8 的内容写成 *_b64，合法文本写成 *_text。
func TestWriteGoldenV2_binaryUsesBase64(t *testing.T) {
	path := filepath.Join(t.TempDir(), "g.json")
	if err := writeGoldenV2(path, sampleObservations()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"body_b64": "//4AgA=="`, `"stdout_b64": "wyg="`, `"body_text": "<html>&nbsp;中文\n</html>"`, `"content_text": "[a]\nb=1\n"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("金样里缺少 %s\n%s", want, raw)
		}
	}
}

// goldenHTTPBase 是一条最小的合法 http 观测，下面的非法用例都在它的基础上改动。
const goldenHTTPBase = `{"kind":"http","request":{"method":"GET","target":"/x","version":"HTTP/1.1","headers":[]},"response":{"version":"HTTP/1.1","status":200,"reason":"OK","headers":[]}}`

// wrapGolden 把若干条观测文本包成一份金样文本。
func wrapGolden(obs ...string) string {
	return `{"spec_version":2,"observations":[` + strings.Join(obs, ",") + `]}`
}

// replaceOnce 把 goldenHTTPBase 里的某一段换成别的文本，并确认基准里确实有这一段。
func replaceOnce(old, repl string) string {
	if !strings.Contains(goldenHTTPBase, old) {
		panic("基准文本里没有 " + old)
	}
	return strings.Replace(goldenHTTPBase, old, repl, 1)
}

// badGolden 是一条“必须被拒绝”的金样文本和期望的错误文本；contains 为真时只要求错误文本包含 want
// （错误文本由标准库生成、随版本可能变化的用例）。
type badGolden struct {
	name     string
	text     string
	want     string
	contains bool
}

// badGoldenCases 覆盖严格读取的每一种失败：顶层、各种类的必填字段、未知字段、取值范围、text 与 b64 冲突、多余内容。
var badGoldenCases = []badGolden{
	{name: "版本不对", text: `{"spec_version":1,"observations":[]}`, want: "不支持的 spec_version=1（当前是 2）"},
	{name: "缺spec_version", text: `{"observations":[]}`, want: "解析金样: 缺少必填字段 spec_version"},
	{name: "缺observations", text: `{"spec_version":2}`, want: "解析金样: 缺少必填字段 observations"},
	{name: "顶层未知字段", text: `{"spec_version":2,"observations":[],"extra":1}`, want: `解析金样: json: unknown field "extra"`},
	{name: "尾随右花括号", text: `{"spec_version":2,"observations":[]}}`, want: "解析金样: JSON 值后面有多余内容"},
	{name: "尾随第二个对象", text: `{"spec_version":2,"observations":[]} {}`, want: "解析金样: JSON 值后面有多余内容"},
	{name: "空文件", text: ``, want: "解析金样: EOF"},
	{name: "未知kind", text: wrapGolden(`{"kind":"dns"}`), want: `观测 #1: 未知的观测 kind="dns"`},
	{name: "缺kind", text: wrapGolden(`{}`), want: "观测 #1: 缺少必填字段 kind"},
	{name: "第二条出错时序号是2", text: wrapGolden(goldenHTTPBase, `{"kind":"x"}`), want: `观测 #2: 未知的观测 kind="x"`},
	{name: "观测不是对象", text: wrapGolden(`[]`), want: "观测 #1: json: cannot unmarshal array", contains: true},
	{name: "http缺request", text: wrapGolden(`{"kind":"http","response":{}}`), want: "观测 #1: 缺少必填字段 request"},
	{name: "http缺reason", text: wrapGolden(replaceOnce(`"reason":"OK",`, ``)), want: "观测 #1: 缺少必填字段 response.reason"},
	{name: "http缺headers", text: wrapGolden(replaceOnce(`"version":"HTTP/1.1","headers":[]},"response"`, `"version":"HTTP/1.1"},"response"`)), want: "观测 #1: 缺少必填字段 request.headers"},
	{name: "请求里出现status", text: wrapGolden(replaceOnce(`"method":"GET"`, `"method":"GET","status":200`)), want: `观测 #1: json: unknown field "status"`},
	{name: "响应里出现method", text: wrapGolden(replaceOnce(`"status":200`, `"status":200,"method":"GET"`)), want: `观测 #1: json: unknown field "method"`},
	{name: "状态码过小", text: wrapGolden(replaceOnce(`"status":200`, `"status":99`)), want: "观测 #1: response: status 必须在 100～999 之间，实际是 99"},
	{name: "状态码过大", text: wrapGolden(replaceOnce(`"status":200`, `"status":1000`)), want: "观测 #1: response: status 必须在 100～999 之间，实际是 1000"},
	{name: "状态码类型错", text: wrapGolden(replaceOnce(`"status":200`, `"status":"200"`)), want: "观测 #1: json: cannot unmarshal string into Go struct field", contains: true},
	{name: "请求体text和b64同时出现", text: wrapGolden(replaceOnce(`"version":"HTTP/1.1","headers":[]},"response"`, `"version":"HTTP/1.1","headers":[],"body_text":"a","body_b64":"YQ=="},"response"`)), want: "观测 #1: request: body_text 与 body_b64 不能同时出现"},
	{name: "请求头是null", text: wrapGolden(replaceOnce(`"version":"HTTP/1.1","headers":[]},"response"`, `"version":"HTTP/1.1","headers":null},"response"`)), want: "观测 #1: request: headers 必须是数组，不能是 null"},
	{name: "响应体text和b64同时出现", text: wrapGolden(replaceOnce(`"reason":"OK"`, `"reason":"OK","body_text":"a","body_b64":"YQ=="`)), want: "观测 #1: response: body_text 与 body_b64 不能同时出现"},
	{name: "响应体b64非法", text: wrapGolden(replaceOnce(`"reason":"OK"`, `"reason":"OK","body_b64":"!!"`)), want: "观测 #1: response: body_b64 不是合法的 Base64: illegal base64 data at input byte 0"},
	{name: "conn缺conn_seq", text: wrapGolden(replaceOnce(`"kind":"http"`, `"kind":"http","conn":1`)), want: "观测 #1: conn 与 conn_seq 必须同时出现且为正数"},
	{name: "conn为负", text: wrapGolden(replaceOnce(`"kind":"http"`, `"kind":"http","conn":-1,"conn_seq":-1`)), want: "观测 #1: conn 与 conn_seq 必须同时出现且为正数"},
	{name: "conn为正而conn_seq为负", text: wrapGolden(replaceOnce(`"kind":"http"`, `"kind":"http","conn":1,"conn_seq":-1`)), want: "观测 #1: conn 与 conn_seq 必须同时出现且为正数"},
	{name: "conn为负而conn_seq为正", text: wrapGolden(replaceOnce(`"kind":"http"`, `"kind":"http","conn":-1,"conn_seq":1`)), want: "观测 #1: conn 与 conn_seq 必须同时出现且为正数"},
	{name: "hook里有未知字段", text: wrapGolden(`{"kind":"hook","path":"/p","index":1,"extra":1,"request":{"method":"POST","target":"/p","version":"HTTP/1.1","headers":[]}}`), want: `观测 #1: json: unknown field "extra"`},
	{name: "cli里有未知字段", text: wrapGolden(`{"kind":"cli","args":[],"exit_code":0,"extra":1}`), want: `观测 #1: json: unknown field "extra"`},
	{name: "file里有未知字段", text: wrapGolden(`{"kind":"file","remote_path":"/a","exists":false,"extra":1}`), want: `观测 #1: json: unknown field "extra"`},
	{name: "hook缺index", text: wrapGolden(`{"kind":"hook","path":"/p","request":{"method":"POST","target":"/p","version":"HTTP/1.1","headers":[]}}`), want: "观测 #1: 缺少必填字段 index"},
	{name: "hook的index为0", text: wrapGolden(`{"kind":"hook","path":"/p","index":0,"request":{"method":"POST","target":"/p","version":"HTTP/1.1","headers":[]}}`), want: "观测 #1: hook 的 path 不能为空且 index 必须从 1 起"},
	{name: "hook的path为空", text: wrapGolden(`{"kind":"hook","path":"","index":1,"request":{"method":"POST","target":"/p","version":"HTTP/1.1","headers":[]}}`), want: "观测 #1: hook 的 path 不能为空且 index 必须从 1 起"},
	{name: "hook缺method", text: wrapGolden(`{"kind":"hook","path":"/p","index":1,"request":{"target":"/p","version":"HTTP/1.1","headers":[]}}`), want: "观测 #1: 缺少必填字段 request.method"},
	{name: "cli缺exit_code", text: wrapGolden(`{"kind":"cli","args":["-v"]}`), want: "观测 #1: 缺少必填字段 exit_code"},
	{name: "cli缺args", text: wrapGolden(`{"kind":"cli","exit_code":0}`), want: "观测 #1: 缺少必填字段 args"},
	{name: "cli的args是null", text: wrapGolden(`{"kind":"cli","args":null,"exit_code":0}`), want: "观测 #1: args 必须是数组，不能是 null"},
	{name: "cli的stdout冲突", text: wrapGolden(`{"kind":"cli","args":[],"exit_code":0,"stdout_text":"a","stdout_b64":"YQ=="}`), want: "观测 #1: stdout_text 与 stdout_b64 不能同时出现"},
	{name: "cli的stderr的b64非法", text: wrapGolden(`{"kind":"cli","args":[],"exit_code":0,"stderr_b64":"*"}`), want: "观测 #1: stderr_b64 不是合法的 Base64: illegal base64 data at input byte 0"},
	{name: "file缺exists", text: wrapGolden(`{"kind":"file","remote_path":"/a"}`), want: "观测 #1: 缺少必填字段 exists"},
	{name: "file缺remote_path", text: wrapGolden(`{"kind":"file","exists":false}`), want: "观测 #1: 缺少必填字段 remote_path"},
	{name: "file的remote_path为空", text: wrapGolden(`{"kind":"file","remote_path":"","exists":false}`), want: "观测 #1: remote_path 不能为空"},
	{name: "file不存在却有大小", text: wrapGolden(`{"kind":"file","remote_path":"/a","exists":false,"size":3}`), want: "观测 #1: exists 为 false 时不能有 size、sha256、content"},
	{name: "file不存在却有内容", text: wrapGolden(`{"kind":"file","remote_path":"/a","exists":false,"content_text":"x"}`), want: "观测 #1: exists 为 false 时不能有 size、sha256、content"},
	{name: "file的content冲突", text: wrapGolden(`{"kind":"file","remote_path":"/a","exists":true,"content_text":"x","content_b64":"eA=="}`), want: "观测 #1: content_text 与 content_b64 不能同时出现"},
}

// TestParseGoldenV2_rejects 每一种格式错误都必须被拒绝，且错误文本符合预期。
func TestParseGoldenV2_rejects(t *testing.T) {
	for _, tc := range badGoldenCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseGoldenV2([]byte(tc.text))
			if err == nil {
				t.Fatalf("期望错误 %q，实际通过", tc.want)
			}
			if tc.contains && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误文本应包含 %q，实际 %q", tc.want, err)
			}
			if !tc.contains && err.Error() != tc.want {
				t.Fatalf("错误文本不符\n期望: %s\n实际: %s", tc.want, err)
			}
		})
	}
}

// TestParseGoldenV2_acceptsBase 基准文本本身是合法的，上面的非法用例都是在它上面改出来的。
func TestParseGoldenV2_acceptsBase(t *testing.T) {
	obs, err := parseGoldenV2([]byte(wrapGolden(goldenHTTPBase)))
	if err != nil || len(obs) != 1 {
		t.Fatalf("%v %v", obs, err)
	}
	if _, err := parseGoldenV2([]byte(wrapGolden(goldenHTTPBase) + " \n\t\n")); err != nil {
		t.Fatalf("尾部空白应当允许: %v", err)
	}
}

// TestParseGoldenV2_statusBounds 状态码的两端 100 和 999 是合法的，不能把边界值当成越界。
func TestParseGoldenV2_statusBounds(t *testing.T) {
	for _, status := range []string{"100", "999"} {
		obs, err := parseGoldenV2([]byte(wrapGolden(replaceOnce(`"status":200`, `"status":`+status))))
		if err != nil || len(obs) != 1 {
			t.Errorf("状态码 %s 应当合法: %v", status, err)
		}
	}
}

// TestWriteAndCloseTemp_closesFile 数据写完后文件被关闭、权限被设成金样权限、内容完整。
func TestWriteAndCloseTemp_closesFile(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), goldenTempGlob)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAndCloseTemp(f, []byte("data")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("文件应已被关闭，再次关闭得到 %v", err)
	}
	if got, err := os.ReadFile(f.Name()); err != nil || string(got) != "data" {
		t.Fatalf("内容 %q 错误 %v", got, err)
	}
}

// TestWriteAndCloseTemp_writeFailure 写入失败时返回写入的错误（不能被随后关闭文件的错误盖掉，也不能被吞掉）。
func TestWriteAndCloseTemp_writeFailure(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), goldenTempGlob)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	err = writeAndCloseTemp(f, []byte("data"))
	if err == nil || !strings.HasPrefix(err.Error(), "write ") {
		t.Fatalf("错误 = %v，期望是写入错误", err)
	}
}

// TestRequireFields_notAnObject 要检查的 JSON 不是对象（或嵌套的值不是对象）时，把解码错误原样交出来，
// 不能当成“字段都缺”。
func TestRequireFields_notAnObject(t *testing.T) {
	if err := requireFields([]byte(`[]`), "", "kind"); err == nil || !strings.Contains(err.Error(), "cannot unmarshal array") {
		t.Errorf("顶层是数组: %v", err)
	}
	if err := requireFields([]byte(`{"request":[]}`), "request", "method"); err == nil || !strings.HasPrefix(err.Error(), "request: ") {
		t.Errorf("嵌套的值是数组: %v", err)
	}
}

// TestLoadGoldenV2_missingFile 金样文件不存在时返回能用 os.IsNotExist 判断的错误。
func TestLoadGoldenV2_missingFile(t *testing.T) {
	_, err := loadGoldenV2(filepath.Join(t.TempDir(), "nope.json"))
	if !os.IsNotExist(err) {
		t.Fatalf("期望文件不存在错误，实际 %v", err)
	}
}

// dirEntryNames 列出目录里的文件名，用来检查有没有遗留的临时文件。
func dirEntryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

// TestWriteGoldenV2_concurrentWritersLeaveNoTemp 多个协程同时往同一目录写不同金样，
// 临时文件名唯一，写完目录里只有各自的金样，没有 .tmp。
func TestWriteGoldenV2_concurrentWritersLeaveNoTemp(t *testing.T) {
	dir := t.TempDir()
	const writers = 8
	var wg sync.WaitGroup
	errs := make([]error, writers)
	for i := range writers {
		wg.Go(func() {
			errs[i] = writeGoldenV2(filepath.Join(dir, fmt.Sprintf("case%d.json", i)), sampleObservations())
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("写入 %d: %v", i, err)
		}
	}
	names := dirEntryNames(t, dir)
	if len(names) != writers {
		t.Fatalf("目录里应当正好有 %d 个金样，实际 %v", writers, names)
	}
	for _, n := range names {
		if strings.HasSuffix(n, ".tmp") {
			t.Fatalf("遗留了临时文件 %s", n)
		}
	}
}

// TestWriteGoldenV2_sameFileConcurrent 多个协程同时写同一个金样，最终文件完整可读，也没有临时文件。
func TestWriteGoldenV2_sameFileConcurrent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "same.json")
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if err := writeGoldenV2(path, sampleObservations()); err != nil {
				t.Errorf("写入: %v", err)
			}
		})
	}
	wg.Wait()
	if _, err := loadGoldenV2(path); err != nil {
		t.Fatalf("最终文件不可读: %v", err)
	}
	if names := dirEntryNames(t, dir); len(names) != 1 {
		t.Fatalf("目录里应当只有一个文件，实际 %v", names)
	}
}

// TestWriteGoldenV2_renameFailureLeavesNoTemp 目标路径是个非空目录时 Rename 失败，
// 返回错误、不留临时文件、目录原样保留。
func TestWriteGoldenV2_renameFailureLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "g.json")
	if err := os.MkdirAll(filepath.Join(target, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeGoldenV2(target, sampleObservations()); err == nil {
		t.Fatal("期望 Rename 失败")
	}
	if names := dirEntryNames(t, dir); len(names) != 1 || names[0] != "g.json" {
		t.Fatalf("不应遗留临时文件，实际 %v", names)
	}
	if st, err := os.Stat(filepath.Join(target, "inner")); err != nil || !st.IsDir() {
		t.Fatalf("原目录被破坏: %v", err)
	}
}

// weirdObs 是一个写不出金样的观测类型，用来触发编码失败。
type weirdObs struct{}

// kindName 返回一个金样里不存在的种类名。
func (weirdObs) kindName() string { return "weird" }

// TestWriteGoldenV2_encodeFailureKeepsExisting 编码失败时既有金样原样保留，也不留临时文件。
func TestWriteGoldenV2_encodeFailureKeepsExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "g.json")
	if err := os.WriteFile(path, []byte("good"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := writeGoldenV2(path, []observation{weirdObs{}})
	if err == nil || !strings.Contains(err.Error(), "未知的观测类型 harness.weirdObs") {
		t.Fatalf("错误文本不符: %v", err)
	}
	if b, readErr := os.ReadFile(path); readErr != nil || string(b) != "good" {
		t.Fatalf("既有金样被改动: %q %v", b, readErr)
	}
	if names := dirEntryNames(t, dir); len(names) != 1 {
		t.Fatalf("遗留了文件: %v", names)
	}
}

// TestWriteGoldenV2_createsParentAndMode 父目录不存在时自动创建，文件权限是 0644（Windows 不检查权限位）。
func TestWriteGoldenV2_createsParentAndMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "b", "g.json")
	if err := writeGoldenV2(path, exactObservations()); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o644 {
		t.Fatalf("权限 %v，期望 0644", st.Mode().Perm())
	}
}

// TestWriteGoldenV2_parentIsFile 父路径是个普通文件时返回错误，不留临时文件。
func TestWriteGoldenV2_parentIsFile(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeGoldenV2(filepath.Join(blocker, "g.json"), exactObservations()); err == nil {
		t.Fatal("期望失败")
	}
	if names := dirEntryNames(t, dir); len(names) != 1 {
		t.Fatalf("遗留了文件: %v", names)
	}
}
