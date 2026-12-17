package harness

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// secretFileRule 是基线配置文件里抹掉 secret 的规则。
var secretFileRule = Rule{In: InBody, Regex: `secret=(.*)`, Shape: "[0-9a-f]{8}", Tag: "secret", Reason: "启动时随机生成"}

// anyRule 返回一条能通过校验的规则，作用位置由参数决定，用来测试“位置不适用于这种观测”。
func anyRule(in Where) Rule {
	return Rule{In: in, Regex: "x", Shape: ".*", Tag: "t", Reason: "测试"}
}

// validationCase 是一条“调用方用错了”的用例：流程执行后用例必须被 Fatalf 终止，文本逐字相同。
type validationCase struct {
	name string
	flow func(c *Case)
	want string
}

// validationCases 覆盖 Case 各个入口对参数和规则的校验。
var validationCases = []validationCase{
	{"HTTPOn用了外来的连接", func(c *Case) { c.HTTPOn(&HTTPConn{}, Request{}) }, "HTTPOn 的连接不是本用例 DialHTTP 返回的"},
	{"HTTPOn传了nil", func(c *Case) { c.HTTPOn(nil, Request{}) }, "HTTPOn 的连接不是本用例 DialHTTP 返回的"},
	{"HTTPOn用了编号越界的外来连接", func(c *Case) { c.HTTPOn(&HTTPConn{id: 9}, Request{}) }, "HTTPOn 的连接不是本用例 DialHTTP 返回的"},
	{"HTTPOn用了编号对得上但不是本用例打开的连接", func(c *Case) {
		c.DialHTTP()
		c.HTTPOn(&HTTPConn{id: 1}, Request{})
	}, "HTTPOn 的连接不是本用例 DialHTTP 返回的"},
	{"HTTPOn请求里有未知变量", func(c *Case) { c.HTTPOn(c.DialHTTP(), Request{Target: "/{{nope}}"}) }, `HTTPOn 准备请求: 未知变量 "nope"`},
	{"HTTP请求里有未知变量", func(c *Case) { c.HTTP(Request{Method: "GET", Target: "/x/{{nope}}"}) }, `HTTP GET /x/{{nope}}: 未知变量 "nope"`},
	{"File的路径不是绝对路径", func(c *Case) { c.File("conf/a", FileOptions{}) }, `File 的远端路径必须是绝对路径，实际是 "conf/a"`},
	{"File带规则却没要内容", func(c *Case) { c.File(configFile, FileOptions{}, secretFileRule) }, "File 带规则时必须设置 FileOptions{Content: true}"},
	{"HookWait次数小于1", func(c *Case) { c.HookWait("/p", 0, time.Second) }, "HookWait 的次数必须从 1 起，实际是 0"},
	{"规则缺少Reason", func(c *Case) { c.HTTP(Request{Target: "/"}, Rule{In: InBody, Regex: "a", Shape: "b"}) }, "规则 #1: 缺少 Reason"},
	{"规则Equals和Shape都给了", func(c *Case) {
		c.HTTP(Request{Target: "/"}, Rule{In: InBody, Regex: "a", Equals: "a", Shape: "b", Reason: "x"})
	}, "规则 #1: 必须且只能指定 Equals 或 Shape 之一"},
	{"第二条规则不合法时编号是2", func(c *Case) {
		c.HTTP(Request{Target: "/"}, anyRule(InBody), Rule{In: InBody, Regex: "a", Equals: "a"})
	}, "规则 #2: 缺少 Reason"},
	{
		"HTTP用了命令行的规则位置", func(c *Case) { c.HTTP(Request{Method: "GET", Target: "/conn/1"}, anyRule(InStdout)) },
		"规范化 HTTP 观测 GET /conn/1: 规则 #1 的作用位置 InStdout 不适用于 http 观测",
	},
	{
		"命令行用了体的规则位置", func(c *Case) { c.CLI([]string{"--help"}, anyRule(InBody)) },
		"规范化命令行观测 [--help]: 规则 #1 的作用位置 InBody 不适用于 cli 观测",
	},
	{"Hook用了标准输出的规则位置", func(c *Case) {
		c.HTTP(Request{Method: "GET", Target: "/index/api/trigger"})
		c.HookWait("/index/hook/on_publish", 1, scenarioHookTimeout, anyRule(InStdout))
	}, "规范化 Hook /index/hook/on_publish 第 1 次: 规则 #1 的作用位置 InStdout 不适用于 hook 观测"},
	{
		"文件用了标准错误的规则位置", func(c *Case) { c.File(binFile, FileOptions{Content: true}, anyRule(InStderr)) },
		"规范化文件观测 /opt/media/conf/data.bin: 规则 #1 的作用位置 InStderr 不适用于 file 观测",
	},
}

// TestCase_validation 调用方用错时，用例被终止，文本逐字相同，且被终止的用例不报别的失败。
func TestCase_validation(t *testing.T) {
	for _, tc := range validationCases {
		t.Run(tc.name, func(t *testing.T) {
			w := runFlow(t, goldenPathIn(t.TempDir()), false, tc.flow)
			requireOnlyFatal(t, w, tc.want)
		})
	}
}

// TestCase_missingPartsAreReported 没有服务、没有 Hook 接收器、没有命令行运行函数时，用到它们的调用被终止并说明原因。
func TestCase_missingPartsAreReported(t *testing.T) {
	steps := []struct {
		name string
		call func(c *Case)
		want string
	}{
		{"HTTP", func(c *Case) { c.HTTP(Request{Target: "/"}) }, "用例没有启动 MediaServer（NoServer）"},
		{"DialHTTP", func(c *Case) { c.DialHTTP() }, "用例没有启动 MediaServer（NoServer）"},
		{"File", func(c *Case) { c.File("/x", FileOptions{}) }, "用例没有启动 MediaServer（NoServer）"},
		{"HookWait", func(c *Case) { c.HookWait("/p", 1, time.Second) }, "Hook 接收器未启动"},
		{"CLI", func(c *Case) { c.CLI([]string{"-v"}) }, "用例没有配置命令行运行函数"},
	}
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			rt := newRecordingT(t, "TestScenario")
			c := newCase(rt, caseEnv{target: TargetGo, golden: goldenPathIn(t.TempDir())})
			rt.runGuarded(func() { s.call(c) })
			if len(rt.fatals) != 1 || rt.fatals[0] != s.want {
				t.Fatalf("fatals=%q，期望 %q", rt.fatals, s.want)
			}
		})
	}
}

// TestCheckCaseName 金样名只能含字母、数字、点、下划线和连字符。
func TestCheckCaseName(t *testing.T) {
	for _, ok := range []string{"TestEnv_getApiList", "a.b-c_d", "A1"} {
		if err := checkCaseName(ok); err != nil {
			t.Fatalf("%q 应当合法: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "a/b", "../x", "a b", "中文", `a\b`, "a\nb"} {
		if err := checkCaseName(bad); err == nil || err.Error() != "金样名含非法字符: "+strconv.Quote(bad) {
			t.Fatalf("%q 应当非法，实际 %v", bad, err)
		}
	}
}

// TestAPI 构造管理接口请求：密钥放第一个参数，其余参数按顺序做 URL 转义，名字前面的斜杠去掉。
func TestAPI(t *testing.T) {
	cases := []struct {
		name string
		kv   []string
		want string
	}{
		{"getThreadsLoad", nil, "/index/api/getThreadsLoad?secret={{secret}}"},
		{"/getThreadsLoad", nil, "/index/api/getThreadsLoad?secret={{secret}}"},
		{"getMediaList", []string{"app", "live stream", "q", "a&b=c", "中", "é"}, "/index/api/getMediaList?secret={{secret}}&app=live+stream&q=a%26b%3Dc&%E4%B8%AD=%C3%A9"},
	}
	for _, tc := range cases {
		req := API(tc.name, tc.kv...)
		if req.Method != "GET" || req.Target != tc.want || req.Body != nil || req.Headers != nil || req.Raw != nil {
			t.Fatalf("%q: %+v", tc.name, req)
		}
	}
}

// TestAPI_oddArgumentsPanics 参数不成对是用法错误，直接 panic 说明。
func TestAPI_oddArgumentsPanics(t *testing.T) {
	defer func() {
		if p := recover(); p != "API kv 必须成对" {
			t.Fatalf("panic 值 %v", p)
		}
	}()
	API("getX", "only-key")
}

// TestResponseJSONString 从响应里按路径取标量：字符串、数字、布尔、null 取得到，对象、数组、不存在的路径取不到。
func TestResponseJSONString(t *testing.T) {
	r := Response{Body: []byte(`{"a":{"b":"c"},"n":1.50,"t":true,"z":null,"arr":[1,2],"obj":{}}`)}
	for path, want := range map[string]string{"a.b": "c", "n": "1.50", "t": "true", "z": "null", "arr[1]": "2"} {
		if got, ok := r.JSONString(path); !ok || got != want {
			t.Fatalf("%s: %q %t", path, got, ok)
		}
	}
	for _, path := range []string{"a", "arr", "obj", "nope", "a.b.c", "arr[5]", "["} {
		if got, ok := r.JSONString(path); ok {
			t.Fatalf("%s 不该取到: %q", path, got)
		}
	}
	if _, ok := (Response{Body: []byte("not json")}).JSONString("a"); ok {
		t.Fatalf("非 JSON 不该取到")
	}
}

// TestReadLocalFile 读本地文件：大小和 sha256 总是有，内容只在要求时给，超过上限要求内容就报错。
func TestReadLocalFile(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "small")
	if err := os.WriteFile(small, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	fr, err := readLocalFile(small, false)
	if err != nil || !fr.Exists || fr.Size != 5 || fr.Content != nil ||
		fr.SHA256 != "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" {
		t.Fatalf("不带内容: %+v %v", fr, err)
	}
	if fr, err = readLocalFile(small, true); err != nil || string(fr.Content) != "hello" {
		t.Fatalf("带内容: %+v %v", fr, err)
	}
	if _, err = readLocalFile(filepath.Join(dir, "missing"), false); err == nil {
		t.Fatalf("不存在的文件应当报错")
	}
}

// TestReadLocalFile_contentCap 内容上限：正好等于上限可以记录，多一个字节就报错并给出办法，不要内容时不受限制。
func TestReadLocalFile_contentCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(path, make([]byte, maxFileContentBytes), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readLocalFile(path, true); err != nil {
		t.Fatalf("正好等于上限应当可以: %v", err)
	}
	if err := os.WriteFile(path, make([]byte, maxFileContentBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := readLocalFile(path, true)
	if err == nil || err.Error() != "文件有 1048577 字节，超过内容记录上限 1048576 字节，去掉 Content 选项只比较大小和哈希" {
		t.Fatalf("报错不对: %v", err)
	}
	if fr, err := readLocalFile(path, false); err != nil || fr.Size != maxFileContentBytes+1 {
		t.Fatalf("不要内容时不受上限限制: %+v %v", fr, err)
	}
}

// TestCase_returnsRealValues 调用返回的是真实结果，不是规范化之后的：随机的 cookie、原始 Date、真实版本号和真实文件内容都拿得到。
func TestCase_returnsRealValues(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	w := runFlow(t, golden, true, func(c *Case) {
		resp := c.HTTP(Request{Method: "GET", Target: "/not_exist_path"})
		if got := dateOf(resp); got != "Thu, 17 Dec 2026 12:00:00 GMT" {
			c.t.Fatalf("Date 头不是真实值: %q", got)
		}
		cfg := c.HTTP(API("getServerConfig"), Rule{In: InBody, Path: "data[0].cookie", Shape: "[0-9a-f]{8}", Tag: "cookie", Reason: "随机"},
			Rule{In: InBody, Path: `data[0]["http.port"]`, Equals: "{{http.port}}", Reason: "端口"})
		if v, ok := cfg.JSONString("data[0].cookie"); !ok || !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(v) {
			c.t.Fatalf("cookie 不是真实值: %q %t", v, ok)
		}
		res := c.CLI([]string{"--help"}, Rule{In: InStdout, Regex: `version (\S+)`, Shape: `[0-9.]+`, Tag: "ver", Reason: "版本"})
		fr := c.File(configFile, FileOptions{Content: true}, secretFileRule)
		if string(res.Stdout) != cliStdoutText || string(fr.Content) != configFileText || fr.Size != int64(len(configFileText)) {
			c.t.Fatalf("命令行或文件不是真实值: %q %+v", res.Stdout, fr)
		}
	})
	if w.rt.failed {
		t.Fatalf("errs=%q fatals=%q", w.rt.errs, w.rt.fatals)
	}
}

// dateOf 取响应里第一个 Date 头的值。
func dateOf(r Response) string {
	for _, h := range r.Headers {
		if h.Name == "Date" {
			return h.Value
		}
	}
	return ""
}

// TestCase_fileObservationUsesNormalizedContent 带规则的文件，金样里的大小和哈希按规范化之后的内容算；
// 文件不存在时规则没有东西可作用，照常记成不存在。
func TestCase_fileObservationUsesNormalizedContent(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	w := runFlow(t, golden, true, func(c *Case) {
		c.File(configFile, FileOptions{Content: true}, secretFileRule)
		c.File(missFile, FileOptions{Content: true}, secretFileRule)
	})
	if w.rt.failed {
		t.Fatalf("errs=%q fatals=%q", w.rt.errs, w.rt.fatals)
	}
	obs := loadRecorded(t, golden)
	cfg, miss := obs[0].(fileObs), obs[1].(fileObs)
	if cfg.size != int64(len(normalizedConfig)) || cfg.sha256 != sha256Hex([]byte(normalizedConfig)) || string(cfg.content) != normalizedConfig {
		t.Fatalf("配置文件观测: %+v", cfg)
	}
	if miss.exists || miss.size != 0 || miss.sha256 != "" || miss.content != nil {
		t.Fatalf("不存在的文件观测: %+v", miss)
	}
	if !strings.HasPrefix(cfg.path, "/opt/media/") {
		t.Fatalf("路径: %q", cfg.path)
	}
}
