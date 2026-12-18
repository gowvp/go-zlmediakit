package apidiff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const (
	// SecretVar 是请求里 secret 的占位符，对照测试台按各自服务的 api.secret 展开。
	SecretVar = "{{secret}}"

	// wrongSecret 是「错 secret」用例使用的取值。
	wrongSecret = "invalid-secret"

	// 请求体的几种 Content-Type。
	contentTypeForm = "application/x-www-form-urlencoded"
	contentTypeJSON = "application/json"
	contentTypeText = "text/plain"
	contentTypeSDP  = "application/sdp"

	// garbageNumber 与 garbageBool 是「类型错」用例放在数字、布尔位置的乱码。
	garbageNumber = "abc"
	garbageBool   = "notabool"

	// specialText 是「特殊字符」用例用的字符串：中文、空格、与号、等号、加号、百分号、引号、尖括号都有，
	// 用来验证 URL 解码、表单解码与 JSON 转义。
	specialText = `中文 a&b=c+d%20"e'f<g>`

	// longValueLen 是「超长」用例里每个字符串参数的长度；多个参数加起来仍小于上游默认的请求大小上限 4096 字节，
	// 这样测的是接口对长参数的处理，而不是 HTTP 层的限长（那属于 HTTP 服务卡）。
	longValueLen = 300

	// overflowNumber 是「越界」用例放在数字位置的取值，超过 64 位整数的范围。
	overflowNumber = "99999999999999999999999"

	// brokenJSONBody 是残缺的 JSON 体：第一个成员还没写完就断了。jsoncpp 解析失败时会保留已经解析出的成员，
	// 所以断在第一个成员的值之前，保证 secret 和其余参数一个都读不到，两种读 JSON 的接口（map 与 json 风格）表现才一致。
	brokenJSONBody = `{"secret":`
)

// Class 是用例的类别，用例名写成「类别/细节」。
type Class string

const (
	// ClassAuth 是鉴权类：无 secret、空 secret、错 secret，以及查询串盖过体的 secret。
	ClassAuth Class = "auth"
	// ClassStyle 是传参方式类：GET 查询串、POST 表单、POST JSON，以及残缺 JSON、错误的 Content-Type。
	ClassStyle Class = "style"
	// ClassPath 是路径写法类：路径大小写。
	ClassPath Class = "path"
	// ClassMissing 是缺必填参数类。
	ClassMissing Class = "missing"
	// ClassEmpty 是必填参数给空串类（上游把空串当缺失）。
	ClassEmpty Class = "empty"
	// ClassType 是参数类型错类。
	ClassType Class = "type"
	// ClassValue 是取值边界类：特殊字符、超长、负数、零、越界。
	ClassValue Class = "value"
	// ClassRepeat 是重复调用类：同一个正常请求再发一次。
	ClassRepeat Class = "repeat"
	// ClassExtra 是规格表里手写的补充用例。
	ClassExtra Class = "extra"
)

// Header 是请求头的一个名值对。
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Case 是为一个接口生成的一条请求。
type Case struct {
	// Name 是「类别/细节」，在同一个接口内唯一。
	Name string `json:"name"`
	// Class 是用例类别。
	Class Class `json:"class"`
	// Method、Target、Headers、Body 就是要发出的请求；Target 里的 secret 用 SecretVar 占位。
	Method  string   `json:"method"`
	Target  string   `json:"target"`
	Headers []Header `json:"headers,omitempty"`
	Body    string   `json:"body,omitempty"`
	// Executes 为 true 表示请求会执行到接口的处理体（鉴权通过、必填参数齐全、传参方式被接受）。
	Executes bool `json:"executes"`
	// Mutates 为 true 表示请求会执行处理体而且这个接口会改服务状态；外部服务上要 ZLM_ALLOW_MUTATE=1 才发。
	Mutates bool `json:"mutates"`
	// Normal 为 true 表示这是带有效 secret 的全参数正常请求，响应体里可能有随机值、端口、计数，要套用接口的命名规则集。
	Normal bool `json:"normal"`
	// SetCookie 为 true 表示响应一定带随机的 Set-Cookie: ZLM_UNLOGIN 头（鉴权失败的 -100 响应）。
	SetCookie bool `json:"set_cookie"`
	// CookieBody 为 true 表示响应体里一定有随机的 cookie 字段（鉴权失败的 -100 响应）。
	CookieBody bool `json:"cookie_body"`
	// MaybeCookie 为 true 表示响应可能带随机的 Set-Cookie 头：请求通过了 secret 鉴权，官方版把这个头放在响应头里，
	// 但只有处理体正常结束或抛出鉴权类异常时才会随响应发出，处理体因缺参数、取值非法等抛出的错误响应里没有它，
	// 所以因接口和请求而异，没法事先判断。
	MaybeCookie bool `json:"maybe_cookie"`
}

// field 是请求里的一个参数。
type field struct {
	name  string
	value string
	kind  Kind
}

// pick 描述一条请求在正常请求基础上的改动。
type pick struct {
	secret *string           // nil 表示不发 secret；否则发这个值
	method string            // 非空时覆盖 GET 的请求方法（只对 map 风格有效）
	omit   string            // 不发的参数名
	empty  string            // 发空串的参数名
	set    map[string]string // 覆盖取值的参数
}

// generator 保存生成用例时用到的接口规格。
type generator struct {
	api API
}

// Cases 返回接口的用例矩阵，顺序固定：鉴权、传参方式、路径、缺参、空参、类型错、取值边界、重复、补充。
// 规格表里写了 Skip 的用例会被去掉（Skip 里的名字必须真实存在，防止规格过期）；
// 标了 Unsafe 的接口会去掉所有会执行处理体的用例。
func (a API) Cases() ([]Case, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	g := generator{api: a}
	var all []Case
	for _, part := range [][]Case{
		g.authCases(), g.styleCases(), g.pathCases(), g.missingCases(), g.typeCases(),
		g.valueCases(), g.repeatCases(), g.extraCases(),
	} {
		all = append(all, part...)
	}
	return a.finish(all)
}

// finish 检查名字唯一，去掉 Skip 指明的用例，Unsafe 接口再去掉会执行处理体的用例。
func (a API) finish(all []Case) ([]Case, error) {
	names := map[string]bool{}
	for _, c := range all {
		if names[c.Name] {
			return nil, fmt.Errorf("用例名 %q 重复", c.Name)
		}
		names[c.Name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(a.Skip)) {
		if !names[name] {
			return nil, fmt.Errorf("skip 里的用例 %q 不存在，规格表可能过期了", name)
		}
	}
	var out []Case
	for _, c := range all {
		if _, skipped := a.Skip[c.Name]; skipped || (a.Unsafe != "" && c.Executes) {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// authCases 生成鉴权类用例：只对检查 secret 的接口生成。请求带全部正常参数，只在 secret 上做文章：
// 无 secret、空 secret、错 secret；map 风格的接口再加一条「查询串里的错 secret 盖过体里的对 secret」。
func (g generator) authCases() []Case {
	if !g.api.secretActive() {
		return nil
	}
	empty, wrong := "", wrongSecret
	var out []Case
	for _, v := range []struct {
		name   string
		secret *string
	}{{"no_secret", nil}, {"empty_secret", &empty}, {"wrong_secret", &wrong}} {
		out = append(out, g.rejected(v.name, g.base(pick{secret: v.secret})))
	}
	if g.api.Style == StyleMap {
		out = append(out, g.rejected("url_overrides_body", g.urlOverridesBody()))
	}
	return out
}

// rejected 组装一条会被鉴权拒绝的用例：不执行处理体，响应体里有随机 cookie，响应头里有 Set-Cookie。
func (g generator) rejected(detail string, r request) Case {
	c := g.newCase(ClassAuth, detail, r)
	c.CookieBody = true
	c.SetCookie = true
	return c
}

// urlOverridesBody 生成「查询串里的 secret 是错的、表单体里的 secret 是对的」的请求：
// 上游合并参数时查询串盖过体，所以仍然鉴权失败；只在 map 风格的接口上有意义。
func (g generator) urlOverridesBody() request {
	r := g.form(pick{secret: secretPtr()})
	r.query = "secret=" + wrongSecret
	return r
}

// styleCases 生成传参方式类用例。map、json 风格有五条；string 风格的体是原始文本，另有五条。
func (g generator) styleCases() []Case {
	if g.api.Style == StyleString {
		return g.stringStyleCases()
	}
	normal := pick{secret: secretPtr()}
	return []Case{
		g.normalCase(ClassStyle, "get", g.get(normal), g.api.Style == StyleMap),
		g.normalCase(ClassStyle, "form", g.form(normal), g.api.Style == StyleMap),
		g.normalCase(ClassStyle, "json", g.jsonReq(normal), true),
		g.droppedArgsCase("json_broken", g.brokenJSON(), true),
		g.droppedArgsCase("text_plain", g.textPlain(), g.api.Style == StyleMap),
	}
}

// stringStyleCases 生成 string 风格接口（webrtc、whip、whep）的传参方式用例：体是原始 SDP 文本，参数只来自 URL。
func (g generator) stringStyleCases() []Case {
	normal := pick{secret: secretPtr()}
	post := func(contentType, body string) request {
		r := g.text(normal)
		r.contentType, r.body = contentType, body
		return r
	}
	return []Case{
		g.normalCase(ClassStyle, "get", g.get(normal), true),
		g.normalCase(ClassStyle, "post", g.text(normal), true),
		g.normalCase(ClassStyle, "post_sdp", post(contentTypeSDP, g.api.Body), true),
		g.normalCase(ClassStyle, "post_empty", post(contentTypeText, ""), true),
		g.normalCase(ClassStyle, "post_json", post(contentTypeJSON, "{}"), true),
	}
}

// pathCases 生成路径大小写用例：官方版的路由表不区分大小写，/INDEX/API/VERSION 也能访问。
func (g generator) pathCases() []Case {
	r := g.base(pick{secret: secretPtr()})
	r.path = strings.ToUpper(r.path)
	return []Case{g.normalCase(ClassPath, "upper", r, true)}
}

// missingCases 生成缺必填参数和必填参数给空串两类用例；它们都在 CHECK_ARGS 处被拒绝，不会执行处理体。
func (g generator) missingCases() []Case {
	var out []Case
	for _, p := range g.api.Params {
		if !p.Required {
			continue
		}
		missing := g.newCase(ClassMissing, p.Name, g.base(pick{secret: secretPtr(), omit: p.Name}))
		empty := g.newCase(ClassEmpty, p.Name, g.base(pick{secret: secretPtr(), empty: p.Name}))
		out = append(out, missing, empty)
	}
	return out
}

// typeCases 生成类型错用例：数字位置放乱码、布尔位置放乱码；字符串参数没有类型，不生成。
func (g generator) typeCases() []Case {
	var out []Case
	for _, p := range g.api.Params {
		garbage := garbageFor(p.Kind)
		if garbage == "" {
			continue
		}
		set := map[string]string{p.Name: garbage}
		out = append(out, g.executing(ClassType, p.Name, pick{secret: secretPtr(), set: set}))
	}
	return out
}

// garbageFor 返回某类参数的乱码取值；字符串没有类型，返回空串表示不生成。
func garbageFor(k Kind) string {
	switch k {
	case KindInt, KindUint, KindFloat:
		return garbageNumber
	case KindBool:
		return garbageBool
	}
	return ""
}

// valueCases 生成取值边界用例：每条用例一次性改写同类的全部参数。
func (g generator) valueCases() []Case {
	numeric := func(v string) map[string]string {
		return g.setWhere(func(p Param) bool { return p.Kind == KindInt || p.Kind == KindUint || p.Kind == KindFloat }, v)
	}
	text := func(v string) map[string]string {
		return g.setWhere(func(p Param) bool { return p.Kind == KindString }, v)
	}
	var out []Case
	for _, v := range []struct {
		name string
		set  map[string]string
	}{
		{"special", text(specialText)},
		{"long", text(strings.Repeat("a", longValueLen))},
		{"negative", numeric("-1")},
		{"zero", numeric("0")},
		{"overflow", numeric(overflowNumber)},
	} {
		if len(v.set) > 0 {
			out = append(out, g.executing(ClassValue, v.name, pick{secret: secretPtr(), set: v.set}))
		}
	}
	return out
}

// setWhere 给满足条件的每个参数都设同一个取值，没有满足条件的参数时返回空 map。
func (g generator) setWhere(match func(Param) bool, value string) map[string]string {
	set := map[string]string{}
	for _, p := range g.api.Params {
		if match(p) {
			set[p.Name] = value
		}
	}
	return set
}

// repeatCases 生成重复调用用例：只对会改状态的接口，同一个正常请求再发一次，验证重复添加、重复关闭的行为。
func (g generator) repeatCases() []Case {
	if g.api.Mutates == "" {
		return nil
	}
	return []Case{g.normalCase(ClassRepeat, "normal", g.base(pick{secret: secretPtr()}), true)}
}

// extraCases 生成规格表里手写的补充用例。
func (g generator) extraCases() []Case {
	var out []Case
	for _, e := range g.api.Extra {
		c := g.executing(ClassExtra, e.Name, pick{secret: secretPtr(), set: e.Set, method: e.Method})
		if e.Mutates != nil {
			c.Mutates = *e.Mutates
		}
		out = append(out, c)
	}
	return out
}

// secretPtr 返回指向 SecretVar 的指针，表示请求带上有效的 secret。
func secretPtr() *string {
	s := SecretVar
	return &s
}

// newCase 用请求组装用例的公共字段：名字、类别、请求；Executes 与相关标志由调用方按情况设。
func (g generator) newCase(class Class, detail string, r request) Case {
	c := Case{Name: string(class) + "/" + detail, Class: class, Method: r.method, Target: r.path, Body: r.body}
	if r.query != "" {
		c.Target += "?" + r.query
	}
	if r.contentType != "" {
		c.Headers = append(c.Headers, Header{Name: "Content-Type", Value: r.contentType})
	}
	if r.body == "" && slices.Contains([]string{"POST", "PUT", "PATCH"}, r.method) {
		c.Headers = append(c.Headers, Header{Name: "Content-Length", Value: "0"})
	}
	return c
}

// normalCase 组装一条带有效 secret 的全参数正常请求：reaches 表示这种传参方式是否会被接口接受并走到处理体。
func (g generator) normalCase(class Class, detail string, r request, reaches bool) Case {
	c := g.newCase(class, detail, r)
	c.Normal = reaches
	c.Executes = reaches
	c.Mutates = reaches && g.api.Mutates != ""
	c.MaybeCookie = reaches && g.api.secretActive()
	return c
}

// executing 组装一条会执行处理体的变体请求（类型错、取值边界、补充用例）；传参方式用接口的基础方式。
func (g generator) executing(class Class, detail string, p pick) Case {
	c := g.newCase(class, detail, g.base(p))
	c.Executes = true
	c.Mutates = g.api.Mutates != ""
	c.MaybeCookie = g.api.secretActive()
	return c
}

// droppedArgsCase 组装「参数被悄悄丢掉」的请求（残缺 JSON、错误的 Content-Type）：
// 请求体里的 secret 和参数都读不到，检查 secret 的接口会返回 -100；reaches 为 false 表示传参方式根本不被接受。
func (g generator) droppedArgsCase(detail string, r request, reaches bool) Case {
	c := g.newCase(ClassStyle, detail, r)
	if !reaches {
		return c
	}
	c.SetCookie = g.api.secretActive()
	c.CookieBody = g.api.secretActive()
	c.Executes = !g.api.secretActive()
	c.Mutates = c.Executes && g.api.Mutates != ""
	return c
}

// request 是还没写成 Case 的请求：路径、查询串、Content-Type 和体。
type request struct {
	method      string
	path        string
	query       string
	contentType string
	body        string
}

// base 返回接口的基础传参方式的请求：map 用 GET 查询串，json 用 POST JSON，string 用 POST 文本加 URL 参数。
func (g generator) base(p pick) request {
	switch g.api.Style {
	case StyleJSON:
		return g.jsonReq(p)
	case StyleString:
		return g.text(p)
	}
	return g.get(p)
}

// fields 按规格表顺序列出请求参数：secret 在最前面，再按 pick 的改动取舍每个参数。
func (g generator) fields(p pick) []field {
	var out []field
	if p.secret != nil {
		out = append(out, field{name: "secret", value: *p.secret, kind: KindString})
	}
	for _, par := range g.api.Params {
		if par.Name == p.omit {
			continue
		}
		v := par.Sample
		if over, ok := p.set[par.Name]; ok {
			v = over
		}
		if par.Name == p.empty {
			v = ""
		}
		out = append(out, field{name: par.Name, value: v, kind: par.Kind})
	}
	return out
}

// get 生成 GET 请求：全部参数写在查询串里；补充用例指定了别的方法时用那个方法，参数仍在查询串里。
func (g generator) get(p pick) request {
	method := "GET"
	if p.method != "" {
		method = p.method
	}
	return request{method: method, path: g.api.Path, query: encodePairs(g.fields(p))}
}

// form 生成 POST 表单请求：全部参数写在体里。
func (g generator) form(p pick) request {
	return request{method: "POST", path: g.api.Path, contentType: contentTypeForm, body: encodePairs(g.fields(p))}
}

// jsonReq 生成 POST JSON 请求：数字和布尔参数写成 JSON 数字和布尔，其余写成字符串。
func (g generator) jsonReq(p pick) request {
	return request{method: "POST", path: g.api.Path, contentType: contentTypeJSON, body: encodeJSON(g.fields(p))}
}

// text 生成 string 风格的正常请求：参数写在 URL 里，体是规格表里的原始文本。
func (g generator) text(p pick) request {
	ct := g.api.ContentType
	if ct == "" {
		ct = contentTypeText
	}
	return request{method: "POST", path: g.api.Path, query: encodePairs(g.fields(p)), contentType: ct, body: g.api.Body}
}

// brokenJSON 生成残缺的 JSON 请求：Content-Type 是 JSON，体在第一个成员的值之前就断了。
func (g generator) brokenJSON() request {
	return request{method: "POST", path: g.api.Path, contentType: contentTypeJSON, body: brokenJSONBody}
}

// textPlain 生成 Content-Type 为 text/plain 的表单体：上游只认表单与 JSON，别的类型的体整个丢掉。
func (g generator) textPlain() request {
	return request{method: "POST", path: g.api.Path, contentType: contentTypeText, body: encodePairs(g.fields(pick{secret: secretPtr()}))}
}

// encodePairs 把参数写成 a=b&c=d：名字和取值做 URL 转义，只有 SecretVar 原样保留，让测试台去展开。
func encodePairs(fs []field) string {
	parts := make([]string, 0, len(fs))
	for _, f := range fs {
		v := url.QueryEscape(f.value)
		if f.value == SecretVar {
			v = f.value
		}
		parts = append(parts, url.QueryEscape(f.name)+"="+v)
	}
	return strings.Join(parts, "&")
}

// encodeJSON 把参数写成一个 JSON 对象，键保持规格表顺序；能当数字或布尔的取值写成数字或布尔，其余写成字符串。
func encodeJSON(fs []field) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, f := range fs {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(jsonText(f.name))
		b.WriteByte(':')
		b.WriteString(jsonValue(f))
	}
	b.WriteByte('}')
	return b.String()
}

// jsonValue 返回参数取值的 JSON 写法。
func jsonValue(f field) string {
	switch f.kind {
	case KindInt, KindUint, KindFloat:
		if isJSONNumber(f.value) {
			return f.value
		}
	case KindBool:
		if b, err := strconv.ParseBool(f.value); err == nil {
			return strconv.FormatBool(b)
		}
	}
	return jsonText(f.value)
}

// isJSONNumber 判断文字是不是合法的 JSON 数字字面量。
func isJSONNumber(s string) bool {
	if !json.Valid([]byte(s)) {
		return false
	}
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

// jsonText 把字符串写成 JSON 字符串字面量：不转义 < > &，保证请求体里的字节和规格表里写的一致。
func jsonText(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return strconv.Quote(s)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}
