package apidiff

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// realGoldenPath 是官方版 getApiList 的真实金样，相对本包目录。
const realGoldenPath = "../../testdata/golden/conformance/TestEnv_getApiList.json"

// TestDraftSpec_filtersByBaseline 验证草稿只收官方版列出的接口：源码里有而官方版没有的写进说明，官方版有而源码里没抽到的也写进说明；
// 必填参数、原文和常见参数的样例取自源码。
func TestDraftSpec_filtersByBaseline(t *testing.T) {
	ex := loadMini(t)
	baseline := []string{"/index/", "/index/api/getThing", "/index/api/jsonOnly", "/index/api/ghost"}
	spec, notes := DraftSpec(ex, baseline)
	var names []string
	for _, a := range spec.APIs {
		names = append(names, a.Name)
	}
	if !slices.Equal(names, []string{"getThing", "index", "jsonOnly"}) {
		t.Fatalf("草稿接口 = %v", names)
	}
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, "官方版 getApiList 里有 /index/api/ghost，源码里没有抽到") ||
		!strings.Contains(joined, "源码里有 /index/api/guardedFoo（条件 \"defined(ENABLE_FOO)\"）") {
		t.Fatalf("说明 = %s", joined)
	}
	get, found := spec.Find("getThing")
	if !found {
		t.Fatal("草稿里没有 getThing")
	}
	if get.RequiredText != `"vhost", "app", "stream"` || !get.Params[0].Required || get.Params[0].Sample != "__defaultVhost__" || get.Params[1].Sample != "live" {
		t.Fatalf("getThing 草稿 = %+v", get)
	}
	if get.Params[3].Name != "count" || get.Params[3].Sample != "" || get.Params[3].Required {
		t.Fatalf("没有样例的参数应当留空: %+v", get.Params[3])
	}
}

// TestDraftSpec_withoutBaselineKeepsAll 验证没给官方版列表时全收，也没有说明。
func TestDraftSpec_withoutBaselineKeepsAll(t *testing.T) {
	ex := loadMini(t)
	spec, notes := DraftSpec(ex, nil)
	if len(spec.APIs) != len(ex) || len(notes) != 0 {
		t.Fatalf("接口 %d 个（期望 %d），说明 %v", len(spec.APIs), len(ex), notes)
	}
}

// TestBaselinePaths 验证从官方版金样里取接口路径：合法的、各种残缺的。
func TestBaselinePaths(t *testing.T) {
	ok := `{"observations":[{"kind":"http","response":{"body_text":"{\"code\":0,\"data\":[\"/index/\",\"/index/api/a\"]}"}}]}`
	paths, err := BaselinePaths([]byte(ok))
	if err != nil || !slices.Equal(paths, []string{"/index/", "/index/api/a"}) {
		t.Fatalf("合法金样: %v, %v", paths, err)
	}
	bad := map[string]string{
		"不是 JSON":    `nope`,
		"没有观测":       `{"observations":[]}`,
		"第一条不是 http": `{"observations":[{"kind":"cli"}]}`,
		"响应体不是 JSON": `{"observations":[{"kind":"http","response":{"body_text":"x"}}]}`,
		"code 不是 0":  `{"observations":[{"kind":"http","response":{"body_text":"{\"code\":-1,\"data\":[\"/a\"]}"}}]}`,
		"data 为空":    `{"observations":[{"kind":"http","response":{"body_text":"{\"code\":0,\"data\":[]}"}}]}`,
	}
	for name, data := range bad {
		if _, err := BaselinePaths([]byte(data)); err == nil {
			t.Errorf("%s 应当报错", name)
		}
	}
}

// TestBaselinePaths_realGolden 验证真实金样：官方版 getApiList 一共 74 个路径，含根路径和自己。
func TestBaselinePaths_realGolden(t *testing.T) {
	raw, err := os.ReadFile(realGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := BaselinePaths(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 74 || !slices.Contains(paths, "/index/") || !slices.Contains(paths, "/index/api/getApiList") {
		t.Fatalf("路径 %d 个: %v", len(paths), paths)
	}
}

// extractedThing 返回与 goodAPI 一致的源码抽取结果，各用例在它基础上改一处。
func extractedThing() Extracted {
	return Extracted{
		Path: "/index/api/getThing", Name: "getThing", Style: StyleMap, Secret: true,
		Checks: []Check{{Names: []string{"vhost", "app"}, Text: `"vhost", "app"`}},
		Params: []ParamHint{{"vhost", KindString}, {"app", KindString}, {"count", KindInt}, {"hidden", KindString}},
	}
}

// TestCheckSpec_consistent 验证规格表与源码、官方版一致时没有错误，源码里多出来的参数只是提醒。
func TestCheckSpec_consistent(t *testing.T) {
	spec := Spec{Version: SpecVersion, APIs: []API{goodAPI()}}
	res := CheckSpec(spec, []Extracted{extractedThing()}, []string{"/index/api/getThing"})
	if len(res.Errors) != 0 {
		t.Fatalf("不该有错误: %v", res.Errors)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "hidden") {
		t.Fatalf("提醒 = %v", res.Notes)
	}
}

// TestCheckSpec_findsMismatches 验证各种不一致都被报成错误：secret、必填、原文、接口集合两个方向。
func TestCheckSpec_findsMismatches(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*API)
		paths  []string
		want   string
	}{
		{"secret 没标", func(a *API) { a.Secret = false }, []string{"/index/api/getThing"}, "CHECK_SECRET"},
		{"必填没标", func(a *API) { a.Params[1].Required = false }, []string{"/index/api/getThing"}, "没有登记为必填"},
		{"原文不同", func(a *API) { a.RequiredText = `"vhost","app"` }, []string{"/index/api/getThing"}, "CHECK_ARGS 原文"},
		{"官方版有而规格表没有", func(a *API) {}, []string{"/index/api/getThing", "/index/api/other"}, "规格表里没有"},
		{"规格表有而官方版没有", func(a *API) {}, []string{"/index/api/other"}, "官方版 getApiList 里没有"},
	}
	for _, c := range cases {
		a := goodAPI()
		c.mutate(&a)
		res := CheckSpec(Spec{Version: SpecVersion, APIs: []API{a}}, []Extracted{extractedThing()}, c.paths)
		if !strings.Contains(strings.Join(res.Errors, "\n"), c.want) {
			t.Errorf("%s: 错误 = %v，期望包含 %q", c.name, res.Errors, c.want)
		}
	}
}

// TestCheckSpec_ignoresUnknownExtracted 验证源码里有、规格表里没有的接口不在逐项核对里报错（由集合比较报告）。
func TestCheckSpec_ignoresUnknownExtracted(t *testing.T) {
	other := extractedThing()
	other.Name, other.Path = "other", "/index/api/other"
	spec := Spec{Version: SpecVersion, APIs: []API{goodAPI()}}
	res := CheckSpec(spec, []Extracted{other}, []string{"/index/api/getThing"})
	if len(res.Errors) != 0 || len(res.Notes) != 0 {
		t.Fatalf("结果 = %+v", res)
	}
}
