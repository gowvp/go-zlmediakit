package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/apidiff"
)

// miniSource 是夹具源码的路径，相对本包目录。
const miniSource = "../../testdata/webapi_mini.cpp"

// testFilePerm 是测试里写临时文件的权限。
const testFilePerm = 0o644

// result 是一次命令行运行的退出码、标准输出和标准错误。
type result struct {
	code int
	out  string
	err  string
}

// runCmd 运行命令行并收集结果。
func runCmd(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	var o, e bytes.Buffer
	code := run(args, streams{in: strings.NewReader(stdin), out: &o, err: &e})
	return result{code: code, out: o.String(), err: e.String()}
}

// write 在目录里写一个文件并返回路径。
func write(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text), testFilePerm); err != nil {
		t.Fatal(err)
	}
	return path
}

// readText 读一个文件的全部内容，读不了就让测试失败。
func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// inputs 是一套输入文件的路径。
type inputs struct {
	src, spec, owners, baseline string
}

// fixtureFiles 在临时目录里造一套自洽的输入：两个接口的源码、规格表、负责卡表和官方版 getApiList 金样。
func fixtureFiles(t *testing.T) inputs {
	t.Helper()
	dir := t.TempDir()
	src := write(t, dir, "WebApi.cpp", `
api_regist("/index/api/getThing", [](API_ARGS_MAP) { CHECK_SECRET(); CHECK_ARGS("vhost", "app"); });
api_regist("/index/", [](API_ARGS_MAP) {});`)
	s := apidiff.Spec{Version: apidiff.SpecVersion, Source: "测试", APIs: []apidiff.API{
		{Name: "getThing", Path: "/index/api/getThing", Style: apidiff.StyleMap, Secret: true, RequiredText: `"vhost", "app"`, Params: []apidiff.Param{
			{Name: "vhost", Kind: apidiff.KindString, Required: true, Sample: "v"},
			{Name: "app", Kind: apidiff.KindString, Required: true, Sample: "live"},
		}},
		{Name: "index", Path: "/index/", Style: apidiff.StyleMap},
	}}
	data, err := apidiff.MarshalSpec(s)
	if err != nil {
		t.Fatal(err)
	}
	spec := write(t, dir, "params.json", string(data))
	own, err := apidiff.MarshalOwners(apidiff.Owners{Version: apidiff.OwnersVersion, APIs: map[string]apidiff.Owner{
		"getThing": {Card: "ZLM-57"}, "index": {Card: "ZLM-57", Pending: "实现后删除"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	owners := write(t, dir, "owners.json", string(own))
	baseline := write(t, dir, "golden.json",
		`{"observations":[{"kind":"http","response":{"body_text":"{\"code\":0,\"data\":[\"/index/\",\"/index/api/getThing\"]}"}}]}`)
	return inputs{src: src, spec: spec, owners: owners, baseline: baseline}
}

// TestRun_usageErrors 验证用法错误：没有参数、未知子命令、认不出的选项都以退出码 2 结束并给出提示。
func TestRun_usageErrors(t *testing.T) {
	if r := runCmd(t, ""); r.code != exitUsage || !strings.Contains(r.err, "用法") {
		t.Errorf("无参数: %+v", r)
	}
	if r := runCmd(t, "", "frobnicate"); r.code != exitUsage || !strings.Contains(r.err, "未知子命令") {
		t.Errorf("未知子命令: %+v", r)
	}
	if r := runCmd(t, "", "gen", "-nope"); r.code != exitUsage {
		t.Errorf("未知选项: %+v", r)
	}
}

// TestRun_extract 验证 extract：产出能读回的规格表草稿；给了官方版金样就只收其中的接口，说明写到标准错误；可以写到文件。
func TestRun_extract(t *testing.T) {
	r := runCmd(t, "", "extract", "-src", miniSource)
	var draft apidiff.Spec
	if err := json.Unmarshal([]byte(r.out), &draft); r.code != 0 || err != nil || draft.Version != apidiff.SpecVersion || len(draft.APIs) != 11 {
		t.Fatalf("草稿不对: code=%d err=%v 接口 %d 个", r.code, err, len(draft.APIs))
	}
	fx := fixtureFiles(t)
	outFile := filepath.Join(t.TempDir(), "draft.json")
	r = runCmd(t, "", "extract", "-src", miniSource, "-baseline", fx.baseline, "-out", outFile)
	if r.code != 0 || r.out != "" || !strings.Contains(r.err, "说明:") {
		t.Fatalf("带金样: %+v", r)
	}
	if data, err := os.ReadFile(outFile); err != nil || !strings.Contains(string(data), `"getThing"`) {
		t.Fatalf("草稿文件: %v", err)
	}
}

// TestRun_extractErrors 验证 extract 的错误：源码不存在时提示 ZLM_REF_DIR，金样不存在或残缺也报错。
func TestRun_extractErrors(t *testing.T) {
	if r := runCmd(t, "", "extract", "-src", "nope.cpp"); r.code != exitUsage || !strings.Contains(r.err, refDirEnv) {
		t.Errorf("源码不存在: %+v", r)
	}
	if r := runCmd(t, "", "extract", "-src", miniSource, "-baseline", "nope.json"); r.code != exitUsage {
		t.Errorf("金样不存在: %+v", r)
	}
	bad := write(t, t.TempDir(), "bad.json", "{}")
	if r := runCmd(t, "", "extract", "-src", miniSource, "-baseline", bad); r.code != exitUsage {
		t.Errorf("金样残缺: %+v", r)
	}
}

// TestRun_checkOK 验证 check 在输入自洽时退出码 0，并打印接口数和用例数。
func TestRun_checkOK(t *testing.T) {
	fx := fixtureFiles(t)
	r := runCmd(t, "", "check", "-src", fx.src, "-spec", fx.spec, "-owners", fx.owners, "-baseline", fx.baseline)
	if r.code != 0 || !strings.Contains(r.out, "接口 2 个") || !strings.Contains(r.out, "错误 0 处") {
		t.Fatalf("%+v", r)
	}
}

// TestRun_checkFindsProblems 验证 check 发现问题时退出码 1 并逐条打印；输入文件读不了或不合法时退出码 2。
func TestRun_checkFindsProblems(t *testing.T) {
	fx := fixtureFiles(t)
	dir := t.TempDir()
	badSrc := write(t, dir, "WebApi.cpp", `api_regist("/index/api/getThing", [](API_ARGS_MAP) { CHECK_ARGS("vhost", "app", "extra"); });
api_regist("/index/", [](API_ARGS_MAP) {});`)
	r := runCmd(t, "", "check", "-src", badSrc, "-spec", fx.spec, "-owners", fx.owners, "-baseline", fx.baseline)
	if r.code != exitDiff || !strings.Contains(r.out, "错误: getThing: 源码 CHECK_ARGS 要求 extra") {
		t.Errorf("规格与源码不一致: %+v", r)
	}
	if r := runCmd(t, "", "check", "-src", fx.src, "-spec", "nope.json", "-owners", fx.owners, "-baseline", fx.baseline); r.code != exitUsage {
		t.Errorf("规格表不存在: %+v", r)
	}
	emptyOwners := write(t, dir, "o.json", "{}")
	if r := runCmd(t, "", "check", "-src", fx.src, "-spec", fx.spec, "-owners", emptyOwners, "-baseline", fx.baseline); r.code != exitUsage {
		t.Errorf("负责卡表不合法: %+v", r)
	}
}

// TestRun_gen 验证 gen：打印每条用例一行；-api 只打印一个接口；-json 输出能读回；不存在的接口名退出码 2。
func TestRun_gen(t *testing.T) {
	spec := fixtureFiles(t).spec
	r := runCmd(t, "", "gen", "-spec", spec)
	if r.code != 0 || !strings.Contains(r.out, "getThing\tauth/no_secret\tGET /index/api/getThing?") || !strings.Contains(r.out, "index\tstyle/get\t") {
		t.Fatalf("%+v", r)
	}
	if only := runCmd(t, "", "gen", "-spec", spec, "-api", "index"); strings.Contains(only.out, "getThing") || !strings.Contains(only.out, "index\t") {
		t.Errorf("-api 没有生效: %q", only.out)
	}
	var matrix []apiCases
	if js := runCmd(t, "", "gen", "-spec", spec, "-json"); json.Unmarshal([]byte(js.out), &matrix) != nil || len(matrix) != 2 {
		t.Errorf("-json 输出: %q", js.out)
	}
	if r := runCmd(t, "", "gen", "-spec", spec, "-api", "nope"); r.code != exitUsage || !strings.Contains(r.err, "没有接口 nope") {
		t.Errorf("不存在的接口: %+v", r)
	}
}

// TestRun_fmt 验证 fmt：已经是固定格式的文件不动；格式乱了时 -check 只报告不改文件、退出码 1，
// 不带 -check 就写回固定格式；内容不合法或文件读不了时退出码 2。
func TestRun_fmt(t *testing.T) {
	fx := fixtureFiles(t)
	if r := runCmd(t, "", "fmt", "-check", "-spec", fx.spec, "-owners", fx.owners); r.code != 0 || r.out != "" {
		t.Fatalf("固定格式: %+v", r)
	}
	canonical := readText(t, fx.spec)
	messy := strings.ReplaceAll(canonical, "\t", "  ")
	if err := os.WriteFile(fx.spec, []byte(messy), testFilePerm); err != nil {
		t.Fatal(err)
	}
	r := runCmd(t, "", "fmt", "-check", "-spec", fx.spec, "-owners", fx.owners)
	if r.code != exitDiff || !strings.Contains(r.out, fx.spec) || readText(t, fx.spec) != messy {
		t.Fatalf("-check 不该改文件: %+v", r)
	}
	if r := runCmd(t, "", "fmt", "-spec", fx.spec, "-owners", fx.owners); r.code != 0 {
		t.Fatalf("写回: %+v", r)
	}
	if readText(t, fx.spec) != canonical {
		t.Error("没有写回固定格式")
	}
}

// TestRun_fmtErrors 验证 fmt 的错误：规格表或负责卡表不存在、不合法都以退出码 2 结束。
func TestRun_fmtErrors(t *testing.T) {
	fx := fixtureFiles(t)
	if r := runCmd(t, "", "fmt", "-spec", "nope.json", "-owners", fx.owners); r.code != exitUsage {
		t.Errorf("规格表不存在: %+v", r)
	}
	if r := runCmd(t, "", "fmt", "-spec", fx.spec, "-owners", "nope.json"); r.code != exitUsage {
		t.Errorf("负责卡表不存在: %+v", r)
	}
	bad := write(t, t.TempDir(), "bad.json", "{}")
	if r := runCmd(t, "", "fmt", "-spec", bad, "-owners", fx.owners); r.code != exitUsage {
		t.Errorf("规格表不合法: %+v", r)
	}
	if r := runCmd(t, "", "fmt", "-nope"); r.code != exitUsage {
		t.Errorf("未知选项: %+v", r)
	}
}

// reportStream 是一份含一个差异和一个待办的 go test -json 输出。
const reportStream = `{"Action":"output","Test":"TestAPIDiff/readonly/a","Output":"    x.go:1: 不一致\n"}
{"Action":"fail","Test":"TestAPIDiff/readonly/a"}
{"Action":"output","Test":"TestAPIDiff/mutating/b","Output":"    x.go:2: Go 版待实现 (ZLM-60): 条件\n"}
{"Action":"skip","Test":"TestAPIDiff/mutating/b"}
`

// TestRun_report 验证 report：从标准输入读、写到标准输出；-fail-on-diff 有差异时退出码 1；可以从文件读、写到文件；坏输入退出码 2。
func TestRun_report(t *testing.T) {
	r := runCmd(t, reportStream, "report")
	if r.code != 0 || !strings.Contains(r.out, "## 已实现接口的差异（1）") || !strings.Contains(r.out, "| b | ZLM-60 | 条件 |") {
		t.Fatalf("%+v", r)
	}
	if r := runCmd(t, reportStream, "report", "-fail-on-diff"); r.code != exitDiff {
		t.Errorf("有差异时 -fail-on-diff: %+v", r)
	}
	dir := t.TempDir()
	in := write(t, dir, "events.json", reportStream)
	outFile := filepath.Join(dir, "report.md")
	if r := runCmd(t, "", "report", "-in", in, "-out", outFile); r.code != 0 {
		t.Fatalf("文件进文件出: %+v", r)
	}
	if data, err := os.ReadFile(outFile); err != nil || !strings.Contains(string(data), "# api-diff 对照结果") {
		t.Errorf("报告文件: %v", err)
	}
	if r := runCmd(t, "not json at all\n", "report"); r.code != exitUsage {
		t.Errorf("坏输入: %+v", r)
	}
	if r := runCmd(t, "", "report", "-in", filepath.Join(dir, "nope.json")); r.code != exitUsage {
		t.Errorf("输入文件不存在: %+v", r)
	}
}

// TestDefaultSource 验证 WebApi.cpp 默认位置：ZLM_REF_DIR 优先，没设置用上一级的 go-zlmediakit-ref。
func TestDefaultSource(t *testing.T) {
	t.Setenv(refDirEnv, "/x/ref")
	if got := defaultSource(); got != filepath.Join("/x/ref", webAPISourceRel) {
		t.Errorf("设置了环境变量: %s", got)
	}
	t.Setenv(refDirEnv, "")
	if got := defaultSource(); got != filepath.Join(defaultRefDir, webAPISourceRel) {
		t.Errorf("没设置环境变量: %s", got)
	}
}
