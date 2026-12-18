package apidiff

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// TestCases_mapStyleMatrix 验证 map 风格、检查 secret、有两个必填参数的接口生成的用例名和顺序：
// 鉴权 4、传参方式 5、路径 1、缺参与空参各 2、类型错 3、取值边界 5，共 22 条；非会改状态的接口没有重复调用类。
func TestCases_mapStyleMatrix(t *testing.T) {
	got := namesOf(casesOf(t, goodAPI()))
	want := []string{
		"auth/no_secret", "auth/empty_secret", "auth/wrong_secret", "auth/url_overrides_body",
		"style/get", "style/form", "style/json", "style/json_broken", "style/text_plain",
		"path/upper",
		"missing/vhost", "empty/vhost", "missing/app", "empty/app",
		"type/count", "type/enable", "type/ratio",
		"value/special", "value/long", "value/negative", "value/zero", "value/overflow",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("用例名 = %v\n期望 %v", got, want)
	}
}

// TestCases_namesAreValidAndUnique 验证所有用例名都符合 Skip 里能写的格式，并且不重复。
func TestCases_namesAreValidAndUnique(t *testing.T) {
	a := goodAPI()
	a.Mutates = "改状态"
	a.Extra = []Override{{Name: "traversal", Set: map[string]string{"app": "../x"}}}
	seen := map[string]bool{}
	for _, c := range casesOf(t, a) {
		if !caseNameRe.MatchString(c.Name) || seen[c.Name] {
			t.Errorf("用例名 %q 不合法或重复", c.Name)
		}
		seen[c.Name] = true
	}
}

// TestCases_requestShapes 验证几条代表性请求的字节：GET 查询串、表单体、JSON 体里数字与布尔不加引号、鉴权变体、缺参与空参。
func TestCases_requestShapes(t *testing.T) {
	cs := casesOf(t, goodAPI())
	query := "vhost=__defaultVhost__&app=live&count=3&enable=1&ratio=1.5"
	get := caseNamed(t, cs, "style/get")
	if get.Method != "GET" || get.Target != "/index/api/getThing?secret={{secret}}&"+query || get.Body != "" {
		t.Errorf("style/get = %+v", get)
	}
	form := caseNamed(t, cs, "style/form")
	if form.Method != "POST" || form.Target != "/index/api/getThing" || form.Body != "secret={{secret}}&"+query ||
		!slices.Contains(form.Headers, Header{Name: "Content-Type", Value: contentTypeForm}) {
		t.Errorf("style/form = %+v", form)
	}
	js := caseNamed(t, cs, "style/json")
	wantJSON := `{"secret":"{{secret}}","vhost":"__defaultVhost__","app":"live","count":3,"enable":true,"ratio":1.5}`
	if js.Body != wantJSON || !slices.Contains(js.Headers, Header{Name: "Content-Type", Value: contentTypeJSON}) {
		t.Errorf("style/json 体 = %s", js.Body)
	}
	for name, want := range map[string]string{
		"auth/no_secret":          "/index/api/getThing?" + query,
		"auth/empty_secret":       "/index/api/getThing?secret=&" + query,
		"auth/wrong_secret":       "/index/api/getThing?secret=invalid-secret&" + query,
		"auth/url_overrides_body": "/index/api/getThing?secret=invalid-secret",
		"missing/vhost":           "/index/api/getThing?secret={{secret}}&app=live&count=3&enable=1&ratio=1.5",
		"empty/app":               "/index/api/getThing?secret={{secret}}&vhost=__defaultVhost__&app=&count=3&enable=1&ratio=1.5",
		"type/count":              "/index/api/getThing?secret={{secret}}&vhost=__defaultVhost__&app=live&count=abc&enable=1&ratio=1.5",
		"type/enable":             "/index/api/getThing?secret={{secret}}&vhost=__defaultVhost__&app=live&count=3&enable=notabool&ratio=1.5",
		"path/upper":              "/INDEX/API/GETTHING?secret={{secret}}&" + query,
	} {
		if got := caseNamed(t, cs, name).Target; got != want {
			t.Errorf("%s 的目标 = %s\n期望 %s", name, got, want)
		}
	}
}

// TestCases_valueBoundaries 验证取值边界用例：特殊字符做了 URL 转义，超长是 300 个字符，数字类参数一起改写，布尔参数不动。
func TestCases_valueBoundaries(t *testing.T) {
	cs := casesOf(t, goodAPI())
	special := caseNamed(t, cs, "value/special")
	if want := "vhost=" + url.QueryEscape(specialText) + "&app=" + url.QueryEscape(specialText); !strings.Contains(special.Target, want) {
		t.Errorf("value/special = %s", special.Target)
	}
	if long := caseNamed(t, cs, "value/long"); !strings.Contains(long.Target, "vhost="+strings.Repeat("a", longValueLen)+"&") {
		t.Errorf("value/long 里没有 %d 个 a", longValueLen)
	}
	for name, want := range map[string]string{
		"value/negative": "count=-1&enable=1&ratio=-1", "value/zero": "count=0&enable=1&ratio=0",
		"value/overflow": "count=" + overflowNumber + "&enable=1&ratio=" + overflowNumber,
	} {
		if got := caseNamed(t, cs, name).Target; !strings.HasSuffix(got, want) {
			t.Errorf("%s = %s，期望以 %s 结尾", name, got, want)
		}
	}
}

// TestCases_droppedArgs 验证残缺 JSON 和错误 Content-Type 两条「参数被丢掉」的用例：secret 读不到，检查 secret 的接口拿到 -100。
func TestCases_droppedArgs(t *testing.T) {
	cs := casesOf(t, goodAPI())
	broken := caseNamed(t, cs, "style/json_broken")
	if broken.Body != brokenJSONBody || !slices.Contains(broken.Headers, Header{Name: "Content-Type", Value: contentTypeJSON}) {
		t.Errorf("style/json_broken = %+v", broken)
	}
	plain := caseNamed(t, cs, "style/text_plain")
	if !slices.Contains(plain.Headers, Header{Name: "Content-Type", Value: contentTypeText}) || !strings.HasPrefix(plain.Body, "secret={{secret}}&vhost=") {
		t.Errorf("style/text_plain = %+v", plain)
	}
	for _, c := range []Case{broken, plain} {
		if c.Executes || !c.SetCookie || !c.CookieBody || c.Normal {
			t.Errorf("%s 的标志不对: %+v", c.Name, c)
		}
	}
}

// TestCases_flagsForSecretAPI 验证检查 secret 的接口上各类用例的标志：
// 鉴权类不执行处理体，响应一定带随机 cookie（头和体）；正常请求、类型错和取值边界执行，响应可能带 Set-Cookie 头；
// 缺参和空参不执行，响应里没有 cookie（处理体抛出的错误响应不带 Set-Cookie 头）。
func TestCases_flagsForSecretAPI(t *testing.T) {
	cs := casesOf(t, goodAPI())
	type flags struct{ exec, mut, normal, cookie, body, maybe bool }
	want := map[string]flags{
		"auth/no_secret": {false, false, false, true, true, false}, "auth/wrong_secret": {false, false, false, true, true, false},
		"auth/url_overrides_body": {false, false, false, true, true, false},
		"style/get":               {true, false, true, false, false, true}, "style/json": {true, false, true, false, false, true},
		"path/upper": {true, false, true, false, false, true}, "missing/vhost": {false, false, false, false, false, false},
		"empty/app": {false, false, false, false, false, false}, "type/count": {true, false, false, false, false, true},
		"value/long": {true, false, false, false, false, true},
	}
	for name, w := range want {
		c := caseNamed(t, cs, name)
		if got := (flags{c.Executes, c.Mutates, c.Normal, c.SetCookie, c.CookieBody, c.MaybeCookie}); got != w {
			t.Errorf("%s 的标志 = %+v，期望 %+v", name, got, w)
		}
	}
}

// TestCases_mutatingAPI 验证会改状态的接口：多一条重复调用，所有会执行处理体的用例都标为会改状态，不执行的不标。
func TestCases_mutatingAPI(t *testing.T) {
	a := goodAPI()
	a.Mutates = "建流"
	cs := casesOf(t, a)
	repeat := caseNamed(t, cs, "repeat/normal")
	if !repeat.Normal || !repeat.Executes || !repeat.Mutates {
		t.Errorf("repeat/normal = %+v", repeat)
	}
	for _, c := range cs {
		if c.Mutates != c.Executes {
			t.Errorf("%s: Mutates=%t Executes=%t，会改状态的接口两者应一致", c.Name, c.Mutates, c.Executes)
		}
	}
}

// TestCases_apiWithoutSecret 验证不检查 secret 的接口：没有鉴权类用例，残缺 JSON 与错误 Content-Type 都会执行处理体，也没有 cookie 标志。
func TestCases_apiWithoutSecret(t *testing.T) {
	a := goodAPI()
	a.Secret = false
	cs := casesOf(t, a)
	for _, c := range cs {
		if c.Class == ClassAuth || c.SetCookie || c.CookieBody || c.MaybeCookie {
			t.Errorf("%s 不该出现（接口不检查 secret）: %+v", c.Name, c)
		}
	}
	for _, name := range []string{"style/json_broken", "style/text_plain"} {
		if c := caseNamed(t, cs, name); !c.Executes {
			t.Errorf("%s 应当会执行处理体: %+v", name, c)
		}
	}
}

// TestCases_secretUnreached 验证 secret_unreached 的接口：不生成鉴权用例，所有用例都没有登录 cookie 的标志。
func TestCases_secretUnreached(t *testing.T) {
	a := goodAPI()
	a.SecretUnreached = "先校验路径，请求走不到 CHECK_SECRET"
	for _, c := range casesOf(t, a) {
		if c.Class == ClassAuth || c.SetCookie || c.CookieBody || c.MaybeCookie {
			t.Errorf("%s 不该有鉴权或 cookie 标志: %+v", c.Name, c)
		}
	}
}

// TestCases_jsonStyle 验证只收 JSON 的接口：GET、表单、text/plain 都到不了处理体，没有 cookie 标志；
// 类型错的参数在 JSON 里写成字符串。
func TestCases_jsonStyle(t *testing.T) {
	a := goodAPI()
	a.Style = StyleJSON
	cs := casesOf(t, a)
	for _, name := range []string{"style/get", "style/form", "style/text_plain"} {
		if c := caseNamed(t, cs, name); c.Executes || c.Normal || c.SetCookie || c.CookieBody || c.MaybeCookie {
			t.Errorf("%s 到不了处理体，标志应全为 false: %+v", name, c)
		}
	}
	if c := caseNamed(t, cs, "style/json"); !c.Executes || !c.Normal || !c.MaybeCookie {
		t.Errorf("style/json = %+v", c)
	}
	base := caseNamed(t, cs, "type/count")
	if base.Method != "POST" || !strings.Contains(base.Body, `"count":"abc"`) || !strings.Contains(base.Body, `"enable":true`) {
		t.Errorf("type/count = %+v", base)
	}
	if auth := caseNamed(t, cs, "auth/no_secret"); !auth.SetCookie || !auth.CookieBody || strings.Contains(auth.Body, "secret") {
		t.Errorf("auth/no_secret = %+v", auth)
	}
}

// stringAPI 返回一个 string 风格接口的规格。
func stringAPI() API {
	return API{
		Name: "webrtc", Path: "/index/api/webrtc", Style: StyleString, Body: "v=0\r\ns=-\r\n",
		Params: []Param{{Name: "app", Kind: KindString, Sample: "live"}, {Name: "type", Kind: KindString, Sample: "play"}},
	}
}

// TestCases_stringStyle 验证 string 风格接口：体是原始文本，参数在 URL 里；有 GET、POST 文本、SDP、空体、JSON 体五条传参方式用例。
func TestCases_stringStyle(t *testing.T) {
	cs := casesOf(t, stringAPI())
	for _, c := range cs {
		if c.Class == ClassAuth || c.SetCookie || c.MaybeCookie {
			t.Errorf("string 风格示例不检查 secret，不该有 %s", c.Name)
		}
	}
	post := caseNamed(t, cs, "style/post")
	if post.Method != "POST" || post.Target != "/index/api/webrtc?secret={{secret}}&app=live&type=play" || post.Body != "v=0\r\ns=-\r\n" ||
		!slices.Contains(post.Headers, Header{Name: "Content-Type", Value: contentTypeText}) {
		t.Errorf("style/post = %+v", post)
	}
	if sdp := caseNamed(t, cs, "style/post_sdp"); !slices.Contains(sdp.Headers, Header{Name: "Content-Type", Value: contentTypeSDP}) {
		t.Errorf("style/post_sdp = %+v", sdp)
	}
	empty := caseNamed(t, cs, "style/post_empty")
	if empty.Body != "" || !slices.Contains(empty.Headers, Header{Name: "Content-Length", Value: "0"}) {
		t.Errorf("style/post_empty = %+v", empty)
	}
	if js := caseNamed(t, cs, "style/post_json"); js.Body != "{}" || !slices.Contains(js.Headers, Header{Name: "Content-Type", Value: contentTypeJSON}) {
		t.Errorf("style/post_json = %+v", js)
	}
}

// TestCases_unsafe 验证标了 Unsafe 的接口：所有会执行处理体的用例都去掉，只剩被鉴权或参数检查拒绝的请求。
func TestCases_unsafe(t *testing.T) {
	a := goodAPI()
	a.Unsafe = "会让服务退出"
	cs := casesOf(t, a)
	if len(cs) == 0 {
		t.Fatal("鉴权类等不执行的用例应当保留")
	}
	for _, c := range cs {
		if c.Executes {
			t.Errorf("%s 会执行处理体，Unsafe 接口不该保留", c.Name)
		}
	}
	if !slices.Contains(namesOf(cs), "auth/wrong_secret") || !slices.Contains(namesOf(cs), "missing/vhost") {
		t.Errorf("保留的用例 = %v", namesOf(cs))
	}
}

// TestCases_skipAndExtra 验证 Skip 去掉指定用例、Skip 里写了不存在的用例名报错、补充用例按自己的改写生成并可单独指定是否改状态。
func TestCases_skipAndExtra(t *testing.T) {
	a := goodAPI()
	a.Skip = map[string]string{"value/long": "会把测试台撑慢"}
	if slices.Contains(namesOf(casesOf(t, a)), "value/long") {
		t.Error("value/long 应当被跳过")
	}
	a.Skip = map[string]string{"value/nope": "原因"}
	if _, err := a.Cases(); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Errorf("跳过不存在的用例应当报错: %v", err)
	}
	yes := true
	a = goodAPI()
	a.Extra = []Override{{Name: "traversal", Set: map[string]string{"app": "../../etc"}, Mutates: &yes}}
	extra := caseNamed(t, casesOf(t, a), "extra/traversal")
	if !strings.Contains(extra.Target, "app="+url.QueryEscape("../../etc")) || !extra.Executes || !extra.Mutates {
		t.Errorf("extra/traversal = %+v", extra)
	}
}

// TestCases_extraMethod 验证补充用例可以改 HTTP 方法：参数仍在查询串里；DELETE 不带 Content-Length，PUT 没有体时带 Content-Length: 0。
func TestCases_extraMethod(t *testing.T) {
	a := goodAPI()
	a.Extra = []Override{
		{Name: "del", Set: map[string]string{"app": "x"}, Method: "DELETE"},
		{Name: "put", Set: map[string]string{"app": "x"}, Method: "PUT"},
	}
	all := casesOf(t, a)
	del, put := caseNamed(t, all, "extra/del"), caseNamed(t, all, "extra/put")
	if del.Method != "DELETE" || !strings.Contains(del.Target, "app=x") || del.Body != "" || len(del.Headers) != 0 {
		t.Errorf("extra/del = %+v", del)
	}
	if put.Method != "PUT" || len(put.Headers) != 1 || put.Headers[0] != (Header{Name: "Content-Length", Value: "0"}) {
		t.Errorf("extra/put = %+v", put)
	}
}

// TestCases_invalidSpecAndDeterministic 验证坏规格不生成用例；同一规格生成两次结果完全相同。
func TestCases_invalidSpecAndDeterministic(t *testing.T) {
	bad := goodAPI()
	bad.Style = "xml"
	if _, err := bad.Cases(); err == nil {
		t.Error("坏规格应当报错")
	}
	if a, b := mustJSON(t, casesOf(t, goodAPI())), mustJSON(t, casesOf(t, goodAPI())); a != b {
		t.Error("两次生成的结果不同")
	}
}

// mustJSON 把值写成 JSON 文本，失败就让测试终止。
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestEncodeJSON 验证 JSON 体的写法：数字和布尔不加引号，乱码退回字符串，超出 64 位的数字原样保留，
// 尖括号和与号不转义，引号和换行转义。
func TestEncodeJSON(t *testing.T) {
	got := encodeJSON([]field{
		{"n", "7", KindInt},
		{"f", "-1.5e3", KindFloat},
		{"big", overflowNumber, KindInt},
		{"bad", "abc", KindInt},
		{"b", "true", KindBool},
		{"nb", "notabool", KindBool},
		{"s", "<a&\"b\"\n>", KindString},
	})
	want := `{"n":7,"f":-1.5e3,"big":99999999999999999999999,"bad":"abc","b":true,"nb":"notabool","s":"<a&\"b\"\n>"}`
	if got != want {
		t.Fatalf("encodeJSON =\n%s\n期望\n%s", got, want)
	}
	if !json.Valid([]byte(got)) {
		t.Fatal("结果不是合法的 JSON")
	}
}

// TestEncodePairs 验证查询串和表单的写法：名字与取值都转义，只有 SecretVar 原样保留。
func TestEncodePairs(t *testing.T) {
	got := encodePairs([]field{{"secret", SecretVar, KindString}, {"a b", "中&=+", KindString}, {"e", "", KindString}})
	want := "secret={{secret}}&a+b=" + url.QueryEscape("中&=+") + "&e="
	if got != want {
		t.Fatalf("encodePairs = %s，期望 %s", got, want)
	}
}
