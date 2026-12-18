// Package apidiff 是官方版与 Go 版 /index/api/* 接口的差分工具库：
//   - 规格表（testdata/apidiff/params.json）记录每个接口的传参风格、参数、取值样例和是否会改状态；
//   - extract 读上游 server/WebApi.cpp，抽取接口路径与参数，产出规格表草稿，并核对已入库的规格表；
//   - 用例矩阵按规格表为每个接口生成鉴权、缺参、空参、类型错、三种传参等请求；
//   - owners 登记每个接口由哪张卡实现，Go 版还没实现的接口在报告里归为待办；
//   - report 读 go test -json 的输出，分成「已实现接口的差异」和「未实现接口的待办」两张表。
//
// 真正发请求、录金样、比对由 conformance/apidiff_test.go 借对照测试台完成；本包只做不依赖 Docker 的纯逻辑，
// 所以单元测试随 go test ./... 直接跑。
package apidiff

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	// SpecVersion 是规格表当前的格式版本，格式不兼容变化时加一。
	SpecVersion = 1

	// maxFileBytes 是读取规格表、负责卡表、金样这类文本文件的上限，防止误传一个超大文件把内存吃光。
	maxFileBytes = 8 << 20

	// apiPathPrefix 是接口路径的固定前缀。
	apiPathPrefix = "/index/api/"

	// rootAPIName 与 rootAPIPath 是官方版里唯一不在 /index/api/ 下的接口：/index/，内容与 getApiList 相同。
	rootAPIName = "index"
	rootAPIPath = "/index/"

	// maxAPIs 是规格表里接口数量的上限；官方版只有 74 个，留出余量。
	maxAPIs = 256

	// maxParamsPerAPI 是单个接口参数个数的上限。
	maxParamsPerAPI = 64

	// maxNameLen 是接口名、参数名、用例名、规则集名的最大长度。
	maxNameLen = 64

	// maxSampleLen 是参数样例取值的最大长度；超长值由用例矩阵自己生成，不写进规格表。
	maxSampleLen = 4096

	// maxTextLen 是 mutates、unsafe、skip 原因这类说明文字的最大长度。
	maxTextLen = 400
)

// extraMethods 是补充用例允许指定的 HTTP 方法；GET 是默认方法，不用写。
var extraMethods = []string{"POST", "PUT", "PATCH", "DELETE"}

// Style 是接口接收参数的方式，决定用例矩阵用什么传参。
type Style string

const (
	// StyleMap 的接口支持 GET 查询串、POST 表单、POST JSON 三种传参（上游 API_ARGS_MAP）。
	StyleMap Style = "map"

	// StyleJSON 的接口只接受 Content-Type 含 application/json 的请求（上游 API_ARGS_JSON），其余传参得到固定的错误。
	StyleJSON Style = "json"

	// StyleString 的接口把请求体当原始文本（如 SDP），参数只来自 URL（上游 API_ARGS_STRING）。
	StyleString Style = "string"
)

// Kind 是参数取值的类型，用来决定「类型错」用例放什么乱码，以及 JSON 传参时写成数字、布尔还是字符串。
type Kind string

const (
	// KindString 是字符串，任何值都合法，不生成类型错用例。
	KindString Kind = "string"
	// KindInt 是有符号整数。
	KindInt Kind = "int"
	// KindUint 是无符号整数（端口、毫秒数、大小等）。
	KindUint Kind = "uint"
	// KindFloat 是浮点数（倍速等）。
	KindFloat Kind = "float"
	// KindBool 是布尔（上游按 1/0 或 true/false 解释）。
	KindBool Kind = "bool"
)

// 各类名字的格式：接口名可含下划线但不含斜线；参数名可含点（setServerConfig 的参数是配置键）；
// 规则集名全小写；用例名是「类别/细节」；templateRe 匹配样例里的 {{变量}}。
var (
	apiNameRe   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)
	paramNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)
	ruleNameRe  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	caseNameRe  = regexp.MustCompile(`^[a-z_]+/[A-Za-z0-9_.]+$`)
	templateRe  = regexp.MustCompile(`\{\{[A-Za-z0-9_.]+\}\}`)
)

// Param 是接口的一个请求参数。
type Param struct {
	// Name 是参数名，原样出现在请求里。
	Name string `json:"name"`
	// Kind 是取值类型。
	Kind Kind `json:"kind"`
	// Required 为 true 表示缺它时上游 CHECK_ARGS 会拒绝请求。
	Required bool `json:"required,omitempty"`
	// Sample 是正常请求里这个参数的取值；数字和布尔写成字面量，字符串里可以含 {{变量}}。
	Sample string `json:"sample"`
}

// Override 是「在正常请求的基础上改几个参数值」的手写补充用例，用来覆盖路径越界这类只对个别接口有意义的输入。
type Override struct {
	// Name 是用例名里 extra/ 后面的部分。
	Name string `json:"name"`
	// Set 是要改写的参数名和取值（参数必须已在 Params 里登记）。
	Set map[string]string `json:"set"`
	// Mutates 为 true 表示这条请求可能改状态；缺省按接口自己的 Mutates 判断。
	Mutates *bool `json:"mutates,omitempty"`
	// Method 不空时用这个 HTTP 方法发请求（参数仍写在查询串里），用来覆盖只认特定方法的接口，
	// 比如 delete_webrtc 只接受 DELETE；只有 map 风格的接口可以写，取值见 extraMethods。
	Method string `json:"method,omitempty"`
}

// API 是一个接口的规格。
type API struct {
	// Name 是接口名，不含前缀，如 getMediaList；根路径 /index/ 叫 index。
	Name string `json:"name"`
	// Path 是完整路径，必须等于 /index/api/ 加 Name（根路径除外）。
	Path string `json:"path"`
	// Style 是传参方式。
	Style Style `json:"style"`
	// Secret 为 true 表示处理体会检查 secret，用例矩阵才会生成鉴权用例。
	Secret bool `json:"secret"`
	// SecretUnreached 非空表示处理体里有 CHECK_SECRET，但生成的请求走不到它（比如 downloadFile 先校验路径），
	// 内容写明原因；这样的接口不生成鉴权用例，响应里也没有登录用的 cookie。必须同时标 secret。
	SecretUnreached string `json:"secret_unreached,omitempty"`
	// Note 是给审查者看的备注，工具不读它；写接口的特殊行为和样例取值的由来。
	Note string `json:"note,omitempty"`
	// Mutates 写明正常请求会改动什么；空串表示只读。
	Mutates string `json:"mutates,omitempty"`
	// Unsafe 非空表示不能发正常请求（会让服务退出、响应过大等），写明原因；矩阵只保留不会执行处理体的请求。
	Unsafe string `json:"unsafe,omitempty"`
	// RequiredText 是上游 CHECK_ARGS 括号里的原文（宏展开后写进错误信息，逗号后有没有空格各接口不同）。
	RequiredText string `json:"required_text,omitempty"`
	// Params 是全部参数，顺序就是请求里的顺序。
	Params []Param `json:"params,omitempty"`
	// Body 是 string 风格接口正常请求的体。
	Body string `json:"body,omitempty"`
	// ContentType 是 string 风格接口正常请求的 Content-Type，缺省 text/plain。
	ContentType string `json:"content_type,omitempty"`
	// Rules 是对照测试里对正常响应启用的命名规则集（屏蔽随机值、端口、计数等），名字的实现在 conformance 里。
	Rules []string `json:"rules,omitempty"`
	// Extra 是手写补充用例。
	Extra []Override `json:"extra,omitempty"`
	// Skip 是明确不生成的用例名和原因，用来排除对某个接口有害或不稳定的用例，必须写原因。
	Skip map[string]string `json:"skip,omitempty"`
}

// Spec 是规格表的整体。
type Spec struct {
	// Version 是格式版本，必须等于 SpecVersion。
	Version int `json:"version"`
	// Source 说明规格表对应的上游版本。
	Source string `json:"source"`
	// APIs 按接口名升序排列，名字不重复。
	APIs []API `json:"apis"`
}

// Find 按接口名查规格，没有就返回 false。
func (s Spec) Find(name string) (API, bool) {
	i, ok := slices.BinarySearchFunc(s.APIs, name, func(a API, n string) int {
		return strings.Compare(a.Name, n)
	})
	if !ok {
		return API{}, false
	}
	return s.APIs[i], true
}

// LoadSpec 读取并校验规格表文件。
func LoadSpec(path string) (Spec, error) {
	data, err := readLimited(path)
	if err != nil {
		return Spec{}, err
	}
	return ParseSpec(data)
}

// ParseSpec 解析并校验规格表：不认识的字段、末尾多余的内容都算错，免得手写时拼错字段名悄悄不生效。
func ParseSpec(data []byte) (Spec, error) {
	var s Spec
	if err := decodeStrict(data, &s); err != nil {
		return Spec{}, fmt.Errorf("规格表: %w", err)
	}
	if err := s.Validate(); err != nil {
		return Spec{}, err
	}
	return s, nil
}

// MarshalSpec 把规格表写成固定格式的 JSON（制表符缩进、不转义 < > &、末尾换行），方便人工审查差异。
func MarshalSpec(s Spec) ([]byte, error) {
	return marshalIndent(s)
}

// marshalIndent 用制表符缩进写 JSON 并补末尾换行；不转义 HTML 字符，保证 {{变量}} 和 URL 原样可读。
func marshalIndent(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "\t")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decodeStrict 解析 JSON：不认识的字段报错，值之后还有内容也报错。
func decodeStrict(data []byte, v any) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return errors.New("内容为空")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("JSON 值之后还有多余内容")
	}
	return nil
}

// readLimited 读取文件，超过 maxFileBytes 就报错，不把超大文件读进内存。
func readLimited(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > maxFileBytes {
		return nil, fmt.Errorf("%s 有 %d 字节，超过 %d 字节上限", path, info.Size(), maxFileBytes)
	}
	return os.ReadFile(path)
}

// Validate 检查规格表自身是否自洽：版本、排序、重名、路径与名字对应、参数类型与样例。
func (s Spec) Validate() error {
	if s.Version != SpecVersion {
		return fmt.Errorf("规格表版本是 %d，应为 %d", s.Version, SpecVersion)
	}
	if len(s.APIs) == 0 || len(s.APIs) > maxAPIs {
		return fmt.Errorf("接口数量 %d 不在 1 到 %d 之间", len(s.APIs), maxAPIs)
	}
	for i, a := range s.APIs {
		if i > 0 && strings.Compare(s.APIs[i-1].Name, a.Name) >= 0 {
			return fmt.Errorf("接口 %q 重名或没有按名字升序排列（前一个是 %q）", a.Name, s.APIs[i-1].Name)
		}
		if err := a.Validate(); err != nil {
			return fmt.Errorf("接口 %s: %w", a.Name, err)
		}
	}
	return nil
}

// Validate 检查单个接口的规格；用例矩阵生成前也会调用，保证坏规格不会生成出莫名其妙的请求。
func (a API) Validate() error {
	if err := a.validateIdentity(); err != nil {
		return err
	}
	if err := a.validateParams(); err != nil {
		return err
	}
	if err := a.validateExtras(); err != nil {
		return err
	}
	if err := a.validateTexts(); err != nil {
		return err
	}
	if err := a.validateRequiredText(); err != nil {
		return err
	}
	return a.validateStyleFields()
}

// secretActive 表示生成的请求会真正走到 CHECK_SECRET：检查 secret 并且没有标「走不到」。
func (a API) secretActive() bool {
	return a.Secret && a.SecretUnreached == ""
}

// validateIdentity 检查接口名、路径和传参风格。
func (a API) validateIdentity() error {
	if len(a.Name) > maxNameLen || !apiNameRe.MatchString(a.Name) {
		return fmt.Errorf("接口名 %q 不合法", a.Name)
	}
	wantPath := apiPathPrefix + a.Name
	if a.Name == rootAPIName {
		wantPath = rootAPIPath
	}
	if a.Path != wantPath {
		return fmt.Errorf("路径是 %q，应为 %q", a.Path, wantPath)
	}
	if !slices.Contains([]Style{StyleMap, StyleJSON, StyleString}, a.Style) {
		return fmt.Errorf("未知的传参风格 %q", a.Style)
	}
	return nil
}

// validateParams 检查参数个数、名字唯一、类型合法、样例与类型相符。
func (a API) validateParams() error {
	if len(a.Params) > maxParamsPerAPI {
		return fmt.Errorf("参数有 %d 个，超过上限 %d", len(a.Params), maxParamsPerAPI)
	}
	seen := map[string]bool{}
	for _, p := range a.Params {
		if err := p.validate(); err != nil {
			return fmt.Errorf("参数 %q: %w", p.Name, err)
		}
		if seen[p.Name] {
			return fmt.Errorf("参数 %q 重复", p.Name)
		}
		seen[p.Name] = true
	}
	return nil
}

// validate 检查一个参数：名字、类型、样例都要合法；样例必须非空，否则「缺参数」和「正常」分不出来。
func (p Param) validate() error {
	if len(p.Name) > maxNameLen || !paramNameRe.MatchString(p.Name) {
		return errors.New("参数名不合法")
	}
	if !slices.Contains([]Kind{KindString, KindInt, KindUint, KindFloat, KindBool}, p.Kind) {
		return fmt.Errorf("未知类型 %q", p.Kind)
	}
	if p.Sample == "" || len(p.Sample) > maxSampleLen {
		return fmt.Errorf("样例取值为空或超过 %d 字节", maxSampleLen)
	}
	return p.validateSample()
}

// validateSample 检查样例和类型是否相符：数字必须是合法的 JSON 数字（JSON 传参时原样写出），布尔必须能被 ParseBool 解析，
// 字符串里的花括号必须成对地写成 {{变量}}，免得残缺的占位符到了测试台才报「未知变量」。
func (p Param) validateSample() error {
	switch p.Kind {
	case KindInt:
		if _, err := strconv.ParseInt(p.Sample, 10, 64); err != nil {
			return fmt.Errorf("样例 %q 不是合法的整数", p.Sample)
		}
	case KindUint:
		if _, err := strconv.ParseUint(p.Sample, 10, 64); err != nil {
			return fmt.Errorf("样例 %q 不是合法的无符号整数", p.Sample)
		}
	case KindFloat:
		f, err := strconv.ParseFloat(p.Sample, 64)
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) || !json.Valid([]byte(p.Sample)) {
			return fmt.Errorf("样例 %q 不是合法的数字", p.Sample)
		}
	case KindBool:
		if _, err := strconv.ParseBool(p.Sample); err != nil {
			return fmt.Errorf("样例 %q 不是合法的布尔值", p.Sample)
		}
	default:
		return checkTemplate(p.Sample)
	}
	return nil
}

// checkTemplate 检查字符串里的 {{ 与 }} 是否只出现在完整的 {{变量}} 里。
func checkTemplate(s string) error {
	rest := templateRe.ReplaceAllString(s, "")
	if bytes.ContainsAny([]byte(rest), "{}") {
		return fmt.Errorf("样例 %q 里的花括号不是完整的 {{变量}}", s)
	}
	return nil
}

// validateExtras 检查手写补充用例：名字合法唯一，改写的参数必须已登记。
func (a API) validateExtras() error {
	seen := map[string]bool{}
	for _, e := range a.Extra {
		if seen[e.Name] {
			return fmt.Errorf("补充用例 %q 重复", e.Name)
		}
		seen[e.Name] = true
		if err := a.validateExtra(e); err != nil {
			return err
		}
	}
	return nil
}

// validateExtra 检查一条补充用例：名字格式、改写的参数和取值长度、指定的 HTTP 方法。
func (a API) validateExtra(e Override) error {
	if len(e.Name) > maxNameLen || !paramNameRe.MatchString(e.Name) {
		return fmt.Errorf("补充用例名 %q 不合法", e.Name)
	}
	if len(e.Set) == 0 {
		return fmt.Errorf("补充用例 %q 没有改写任何参数", e.Name)
	}
	for _, name := range slices.Sorted(maps.Keys(e.Set)) {
		if !a.hasParam(name) {
			return fmt.Errorf("补充用例 %q 改写了没有登记的参数 %q", e.Name, name)
		}
		if len(e.Set[name]) > maxSampleLen {
			return fmt.Errorf("补充用例 %q 的取值超过 %d 字节", e.Name, maxSampleLen)
		}
	}
	if e.Method != "" && (a.Style != StyleMap || !slices.Contains(extraMethods, e.Method)) {
		return fmt.Errorf("补充用例 %q 的方法 %q 不合法：只有 map 风格的接口能改方法，可选 %v", e.Name, e.Method, extraMethods)
	}
	return nil
}

// hasParam 判断接口是否登记了某个参数。
func (a API) hasParam(name string) bool {
	return slices.ContainsFunc(a.Params, func(p Param) bool { return p.Name == name })
}

// validateTexts 检查说明文字的长度、规则集名字、跳过用例的写法。
func (a API) validateTexts() error {
	for _, t := range []string{a.Mutates, a.Unsafe, a.RequiredText, a.SecretUnreached, a.Note} {
		if len(t) > maxTextLen {
			return fmt.Errorf("说明文字超过 %d 字节", maxTextLen)
		}
	}
	if a.SecretUnreached != "" && !a.Secret {
		return errors.New("写了 secret_unreached 就必须同时标 secret")
	}
	for _, r := range a.Rules {
		if len(r) > maxNameLen || !ruleNameRe.MatchString(r) {
			return fmt.Errorf("规则集名 %q 不合法", r)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(a.Skip)) {
		reason := a.Skip[name]
		if !caseNameRe.MatchString(name) || len(name) > maxNameLen {
			return fmt.Errorf("跳过的用例名 %q 不合法", name)
		}
		if reason == "" || len(reason) > maxTextLen {
			return fmt.Errorf("跳过用例 %q 必须写原因（不超过 %d 字节）", name, maxTextLen)
		}
	}
	return nil
}

// validateRequiredText 检查 required_text 与必填参数一一对应：有必填参数就必须写原文，
// 原文里引号括起来的名字必须正好是必填参数的集合；没有必填参数就不能写原文。
func (a API) validateRequiredText() error {
	var required []string
	for _, p := range a.Params {
		if p.Required {
			required = append(required, p.Name)
		}
	}
	if len(required) == 0 {
		if a.RequiredText != "" {
			return errors.New("没有必填参数却写了 required_text")
		}
		return nil
	}
	if a.RequiredText == "" {
		return errors.New("有必填参数，必须写 required_text（上游 CHECK_ARGS 括号里的原文）")
	}
	got := QuotedNames(a.RequiredText)
	slices.Sort(got)
	slices.Sort(required)
	if !slices.Equal(got, required) {
		return fmt.Errorf("required_text 里的名字 %v 与必填参数 %v 不一致", got, required)
	}
	return nil
}

// quotedRe 匹配双引号括起来的一段文字。
var quotedRe = regexp.MustCompile(`"([^"]*)"`)

// QuotedNames 取出文字里所有双引号括起来的名字，按出现顺序返回；CHECK_ARGS 的原文就是这种写法。
func QuotedNames(text string) []string {
	var out []string
	for _, m := range quotedRe.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return out
}

// validateStyleFields 检查只和传参风格有关的字段：string 风格必须给体，别的风格不能写体。
func (a API) validateStyleFields() error {
	if a.Style == StyleString {
		if a.Body == "" {
			return errors.New("string 风格的接口必须写 body")
		}
		return nil
	}
	if a.Body != "" || a.ContentType != "" {
		return errors.New("只有 string 风格的接口才能写 body 和 content_type")
	}
	return nil
}
