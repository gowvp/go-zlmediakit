package apidiff

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// miniPath 是缩小版 WebApi.cpp 夹具的路径。
const miniPath = "testdata/webapi_mini.cpp"

// miniText 读夹具原文。
func miniText(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(miniPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// loadMini 读夹具并抽取，失败就让测试终止。
func loadMini(t *testing.T) []Extracted {
	t.Helper()
	ex, err := ExtractAPIs(miniText(t))
	if err != nil {
		t.Fatalf("抽取夹具: %v", err)
	}
	return ex
}

// pathOf 在抽取结果里按路径找接口，找不到就让测试失败。
func pathOf(t *testing.T, list []Extracted, path string) Extracted {
	t.Helper()
	for _, e := range list {
		if e.Path == path {
			return e
		}
	}
	t.Fatalf("抽取结果里没有 %s", path)
	return Extracted{}
}

// hintsOf 把参数列表写成「名字:类型」，方便整体比较。
func hintsOf(e Extracted) []string {
	var out []string
	for _, p := range e.Params {
		out = append(out, p.Name+":"+string(p.Kind))
	}
	return out
}

// TestExtract_pathsAndSkips 验证夹具里的 11 个路径都被抽到、按路径排序，注释、字符串、原始字符串里的注册一个都没抽。
func TestExtract_pathsAndSkips(t *testing.T) {
	ex := loadMini(t)
	var got []string
	for _, e := range ex {
		got = append(got, e.Path)
	}
	want := []string{
		"/index/", "/index/api/both", "/index/api/constStringPath", "/index/api/delete_webrtc",
		"/index/api/getThing", "/index/api/guardedFoo", "/index/api/hasBar", "/index/api/jsonOnly",
		"/index/api/noBar", "/index/api/onlyC", "/index/api/twice",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("路径 = %v，期望 %v", got, want)
	}
}

// TestExtract_fullHandler 验证最全的一个接口：secret、跨行 CHECK_ARGS 的原文规整、各类型、hasKey、注释里的 CHECK_ARGS 不算。
func TestExtract_fullHandler(t *testing.T) {
	ex, src := loadMini(t), miniText(t)
	e := pathOf(t, ex, "/index/api/getThing")
	if e.Name != "getThing" || e.Style != StyleMap || !e.Secret {
		t.Fatalf("基本信息不对: %+v", e)
	}
	if len(e.Checks) != 1 || e.Checks[0].Text != `"vhost", "app", "stream"` || !slices.Equal(e.Checks[0].Names, []string{"vhost", "app", "stream"}) {
		t.Fatalf("CHECK_ARGS = %+v", e.Checks)
	}
	want := []string{"vhost:string", "app:string", "stream:string", "count:int", "enable:bool", "name:string", "optional:string", "port:uint", "ratio:float"}
	if got := hintsOf(e); !slices.Equal(got, want) {
		t.Fatalf("参数 = %v，期望 %v", got, want)
	}
	if wantLine := 1 + strings.Count(src[:strings.Index(src, `api_regist("/index/api/getThing"`)], "\n"); e.Line != wantLine {
		t.Fatalf("行号 = %d，期望 %d", e.Line, wantLine)
	}
}

// TestExtract_styles 验证三种传参风格和带 _ASYNC 的变体都认得出来，根路径叫 index。
func TestExtract_styles(t *testing.T) {
	ex := loadMini(t)
	cases := map[string]struct {
		style  Style
		secret bool
		name   string
	}{
		"/index/api/jsonOnly":        {StyleJSON, false, "jsonOnly"},
		"/index/api/delete_webrtc":   {StyleString, true, "delete_webrtc"},
		"/index/api/constStringPath": {StyleMap, false, "constStringPath"},
		"/index/":                    {StyleMap, false, "index"},
	}
	for path, want := range cases {
		e := pathOf(t, ex, path)
		if e.Style != want.style || e.Secret != want.secret || e.Name != want.name {
			t.Errorf("%s = {%s %t %s}，期望 %+v", path, e.Style, e.Secret, e.Name, want)
		}
	}
	if got := hintsOf(pathOf(t, ex, "/index/api/jsonOnly")); !slices.Equal(got, []string{"key:string", "n:int"}) {
		t.Errorf("jsonOnly 参数 = %v", got)
	}
}

// TestExtract_guards 验证预处理条件：#if defined、#ifndef/#else、#elif 取反、#endif 后紧贴注释、条件结束后恢复为空。
func TestExtract_guards(t *testing.T) {
	ex := loadMini(t)
	want := map[string]string{
		"/index/api/guardedFoo": "defined(ENABLE_FOO)",
		"/index/api/noBar":      "!defined(ENABLE_BAR)",
		"/index/api/hasBar":     "defined(ENABLE_BAR)",
		"/index/api/both":       "defined(A) && defined(B)",
		"/index/api/onlyC":      "!(defined(A) && defined(B)) && defined(C)",
		"/index/api/twice":      "!defined(_WIN32) || defined(_WIN32)",
		"/index/api/getThing":   "",
		"/index/":               "",
	}
	for path, guard := range want {
		if got := pathOf(t, ex, path).Guard; got != guard {
			t.Errorf("%s 的条件 = %q，期望 %q", path, got, guard)
		}
	}
}

// TestExtract_duplicateRegistrationsMerge 验证同一路径注册两次时合并：secret 取或，检查与参数取并集并保持先后顺序。
func TestExtract_duplicateRegistrationsMerge(t *testing.T) {
	ex := loadMini(t)
	e := pathOf(t, ex, "/index/api/twice")
	if !e.Secret {
		t.Error("合并后 secret 应为 true（第一处检查了）")
	}
	if len(e.Checks) != 2 || e.Checks[0].Text != `"a"` || e.Checks[1].Text != `"b"` {
		t.Errorf("检查 = %+v", e.Checks)
	}
	if got, want := hintsOf(e), []string{"a:string", "x:int", "b:string", "y:string"}; !slices.Equal(got, want) {
		t.Errorf("参数 = %v，期望 %v", got, want)
	}
}

// TestExtract_errors 验证坏输入：没有注册、没有函数体、括号不配对、路径常量未定义、认不出传参风格，错误里带行号。
func TestExtract_errors(t *testing.T) {
	cases := map[string]string{
		"没有找到任何 api_regist": "int main() { return 0; }",
		"没有函数体":             `api_regist("/index/api/a", f);`,
		"括号没有配对":            "api_regist(\"/index/api/a\", [](API_ARGS_MAP) {\n  CHECK_SECRET();\n",
		"路径常量 nope 没有定义":    "api_regist(nope, [](API_ARGS_MAP) {});",
		"没有 API_ARGS":       `api_regist("/index/api/a", [](int x) {});`,
	}
	for want, src := range cases {
		_, err := ExtractAPIs(src)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("输入 %q: 错误 = %v，期望包含 %q", src, err, want)
		}
	}
	if _, err := ExtractAPIs("\n\napi_regist(nope, [](API_ARGS_MAP) {});"); err == nil || !strings.Contains(err.Error(), "第 3 行") {
		t.Errorf("错误里应带行号: %v", err)
	}
}

// TestExtract_realSource 对上游真实的 WebApi.cpp 抽取：77 个路径，其中 3 个 stack/* 受 VIDEOSTACK 条件编译，
// 所以官方版的 getApiList 只有 74 个；找不到参考副本时跳过（参考副本不在仓库里）。
func TestExtract_realSource(t *testing.T) {
	ref := os.Getenv("ZLM_REF_DIR")
	if ref == "" {
		ref = filepath.Join("..", "..", "..", "go-zlmediakit-ref")
	}
	raw, err := os.ReadFile(filepath.Join(ref, "ZLMediaKit", "server", "WebApi.cpp"))
	if err != nil {
		t.Skipf("没有上游参考副本（ZLM_REF_DIR=%q）: %v", ref, err)
	}
	ex, err := ExtractAPIs(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(ex) != 77 {
		t.Fatalf("抽到 %d 个路径，期望 77", len(ex))
	}
	guarded := 0
	for _, e := range ex {
		if strings.Contains(e.Guard, "ENABLE_VIDEOSTACK") {
			guarded++
		}
	}
	if guarded != 3 {
		t.Fatalf("受 ENABLE_VIDEOSTACK 条件编译的接口有 %d 个，期望 3", guarded)
	}
}
