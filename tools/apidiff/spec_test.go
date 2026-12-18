package apidiff

import (
	"slices"
	"strings"
	"testing"
)

// goodAPI 返回一个自洽的 map 风格接口规格，各用例在它的基础上改一处来触发某条校验。
func goodAPI() API {
	return API{
		Name: "getThing", Path: "/index/api/getThing", Style: StyleMap, Secret: true,
		RequiredText: `"vhost", "app"`,
		Params: []Param{
			{Name: "vhost", Kind: KindString, Required: true, Sample: "__defaultVhost__"},
			{Name: "app", Kind: KindString, Required: true, Sample: "live"},
			{Name: "count", Kind: KindInt, Sample: "3"},
			{Name: "enable", Kind: KindBool, Sample: "1"},
			{Name: "ratio", Kind: KindFloat, Sample: "1.5"},
		},
	}
}

// goodSpec 返回含两个接口的规格表。
func goodSpec() Spec {
	other := goodAPI()
	other.Name, other.Path = "zeta", "/index/api/zeta"
	return Spec{Version: SpecVersion, Source: "测试", APIs: []API{goodAPI(), other}}
}

// apiRejects 是单个接口规格被拒绝的情形：改一处，期望错误里包含的文字。
var apiRejects = []struct {
	name   string
	mutate func(*API)
	want   string
}{
	{"接口名不合法", func(a *API) { a.Name = "1bad" }, "接口名"},
	{"路径与名字不符", func(a *API) { a.Path = "/index/api/other" }, "路径是"},
	{"未知传参风格", func(a *API) { a.Style = "xml" }, "传参风格"},
	{"参数名不合法", func(a *API) { a.Params[2].Name = "bad name" }, "参数名不合法"},
	{"参数重复", func(a *API) { a.Params[3].Name = "count" }, "重复"},
	{"未知类型", func(a *API) { a.Params[2].Kind = "date" }, "未知类型"},
	{"样例为空", func(a *API) { a.Params[2].Sample = "" }, "样例取值为空"},
	{"样例过长", func(a *API) { a.Params[0].Sample = strings.Repeat("a", maxSampleLen+1) }, "样例取值为空或超过"},
	{"整数样例不是整数", func(a *API) { a.Params[2].Sample = "x" }, "整数"},
	{"无符号样例是负数", func(a *API) { a.Params[2].Kind, a.Params[2].Sample = KindUint, "-1" }, "无符号整数"},
	{"浮点样例是 NaN", func(a *API) { a.Params[4].Sample = "NaN" }, "合法的数字"},
	{"浮点样例溢出", func(a *API) { a.Params[4].Sample = "1e999" }, "合法的数字"},
	{"布尔样例不合法", func(a *API) { a.Params[3].Sample = "maybe" }, "布尔"},
	{"占位符残缺", func(a *API) { a.Params[1].Sample = "a{{b" }, "花括号"},
	{"补充用例没有改写", func(a *API) { a.Extra = []Override{{Name: "e", Set: map[string]string{}}} }, "没有改写"},
	{"补充用例改了没登记的参数", func(a *API) { a.Extra = []Override{{Name: "e", Set: map[string]string{"nope": "1"}}} }, "没有登记"},
	{"补充用例重名", func(a *API) {
		o := Override{Name: "e", Set: map[string]string{"count": "1"}}
		a.Extra = []Override{o, o}
	}, "重复"},
	{"规则集名不合法", func(a *API) { a.Rules = []string{"Bad-Name"} }, "规则集名"},
	{"跳过的用例名不合法", func(a *API) { a.Skip = map[string]string{"nope": "原因"} }, "跳过的用例名"},
	{"跳过没写原因", func(a *API) { a.Skip = map[string]string{"auth/no_secret": ""} }, "必须写原因"},
	{"required_text 缺失", func(a *API) { a.RequiredText = "" }, "必须写 required_text"},
	{"required_text 与必填不一致", func(a *API) { a.RequiredText = `"vhost"` }, "不一致"},
	{"没有必填却写了 required_text", func(a *API) {
		a.Params[0].Required, a.Params[1].Required = false, false
	}, "没有必填参数却写了"},
	{"secret_unreached 必须同时标 secret", func(a *API) { a.Secret, a.SecretUnreached = false, "先校验路径" }, "同时标 secret"},
	{"补充用例的方法不合法", func(a *API) { a.Extra = []Override{{Name: "e", Set: map[string]string{"vhost": "v"}, Method: "TRACE"}} }, "方法"},
	{"json 风格不能改补充用例的方法", func(a *API) {
		a.Style, a.Body, a.ContentType = StyleJSON, "", ""
		a.Extra = []Override{{Name: "e", Set: map[string]string{"vhost": "v"}, Method: "DELETE"}}
	}, "方法"},
	{"备注过长", func(a *API) { a.Note = strings.Repeat("x", maxTextLen+1) }, "超过"},
	{"map 风格不能写 body", func(a *API) { a.Body = "x" }, "body"},
	{"string 风格必须写 body", func(a *API) { a.Style = StyleString }, "必须写 body"},
}

// TestAPIValidate_accepts 验证自洽的规格通过校验。
func TestAPIValidate_accepts(t *testing.T) {
	if err := goodAPI().Validate(); err != nil {
		t.Fatal(err)
	}
}

// TestAPIValidate_rejects 验证每一类坏规格都被拒绝，并且错误信息指出原因。
func TestAPIValidate_rejects(t *testing.T) {
	for _, c := range apiRejects {
		a := goodAPI()
		c.mutate(&a)
		err := a.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: 错误 = %v，期望包含 %q", c.name, err, c.want)
		}
	}
}

// TestAPIValidate_tooManyParams 验证参数个数上限。
func TestAPIValidate_tooManyParams(t *testing.T) {
	a := goodAPI()
	a.Params = nil
	a.RequiredText = ""
	for i := range maxParamsPerAPI + 1 {
		a.Params = append(a.Params, Param{Name: "p" + strings.Repeat("x", i), Kind: KindString, Sample: "v"})
	}
	if err := a.Validate(); err == nil || !strings.Contains(err.Error(), "超过上限") {
		t.Fatalf("错误 = %v", err)
	}
}

// TestSpecValidate_rejects 验证整张规格表的校验：版本、空表、没有排序、重名。
func TestSpecValidate_rejects(t *testing.T) {
	bad := func(mutate func(*Spec)) error {
		s := goodSpec()
		mutate(&s)
		return s.Validate()
	}
	cases := map[string]error{
		"版本":   bad(func(s *Spec) { s.Version = 9 }),
		"空表":   bad(func(s *Spec) { s.APIs = nil }),
		"没有排序": bad(func(s *Spec) { s.APIs[0], s.APIs[1] = s.APIs[1], s.APIs[0] }),
		"重名": bad(func(s *Spec) {
			s.APIs[1] = s.APIs[0]
		}),
	}
	for name, err := range cases {
		if err == nil {
			t.Errorf("%s: 应当被拒绝", name)
		}
	}
	if err := goodSpec().Validate(); err != nil {
		t.Fatalf("自洽的规格表不该报错: %v", err)
	}
}

// TestParseSpec_strict 验证解析很严格：不认识的字段、末尾多余内容、空内容都报错，拼错字段名不会悄悄不生效。
func TestParseSpec_strict(t *testing.T) {
	good, err := MarshalSpec(goodSpec())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseSpec(good); err != nil {
		t.Fatalf("合法内容: %v", err)
	}
	cases := map[string][]byte{
		"未知字段":    []byte(strings.Replace(string(good), `"secret"`, `"secrt"`, 1)),
		"末尾多余内容":  append(slices.Clone(good), []byte("{}")...),
		"空内容":     []byte("  \n"),
		"不是 JSON": []byte("version: 1"),
	}
	for name, data := range cases {
		if _, err := ParseSpec(data); err == nil {
			t.Errorf("%s: 应当报错", name)
		}
	}
}

// TestMarshalSpec_roundTrip 验证写出再读回得到同样的规格，格式是制表符缩进、不转义尖括号和与号、末尾换行。
func TestMarshalSpec_roundTrip(t *testing.T) {
	s := goodSpec()
	s.APIs[0].Params[0].Sample = "<a&b>{{secret}}"
	data, err := MarshalSpec(s)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "\n\t\"apis\"") || !strings.HasSuffix(text, "\n") || strings.Contains(text, `\u003c`) {
		t.Fatalf("格式不对:\n%s", text)
	}
	back, err := ParseSpec(data)
	if err != nil {
		t.Fatal(err)
	}
	if back.APIs[0].Params[0].Sample != "<a&b>{{secret}}" || len(back.APIs) != 2 {
		t.Fatalf("读回的内容不一致: %+v", back.APIs[0].Params[0])
	}
}

// TestSpecFind 验证按名字二分查找。
func TestSpecFind(t *testing.T) {
	s := goodSpec()
	if a, ok := s.Find("zeta"); !ok || a.Name != "zeta" {
		t.Fatalf("Find(zeta) = %v, %v", a.Name, ok)
	}
	if _, ok := s.Find("middle"); ok {
		t.Fatal("不存在的名字不该找到")
	}
}

// TestLoadSpec_errors 验证读文件的错误：文件不存在、文件超过上限。
func TestLoadSpec_errors(t *testing.T) {
	if _, err := LoadSpec("testdata/不存在.json"); err == nil {
		t.Fatal("不存在的文件应当报错")
	}
	big := t.TempDir() + "/big.json"
	if err := writeFile(big, strings.Repeat(" ", maxFileBytes+1)); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSpec(big); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("超大文件的错误 = %v", err)
	}
}
