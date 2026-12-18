package apidiff

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// 抽取用到的正则。它们都在「原文」上匹配，匹配起点落在注释或字符串里的一律丢弃（见 codeMatches）。
var (
	// registerRe 匹配 api_regist("路径", 或 api_regist(路径常量名,；函数定义行（参数是 const string &）不会匹配。
	registerRe = regexp.MustCompile(`\bapi_regist\(\s*(?:"([^"]*)"|([A-Za-z_][A-Za-z0-9_]*))\s*,`)
	// argsKindRe 从 lambda 的参数表里认出处理函数的类型：API_ARGS_MAP、API_ARGS_JSON_ASYNC 等。
	argsKindRe = regexp.MustCompile(`API_ARGS_(MAP|JSON|STRING)(_ASYNC)?`)
	// checkArgsRe 匹配 CHECK_ARGS(...)，括号里只有字符串字面量和逗号，不会嵌套括号。
	checkArgsRe = regexp.MustCompile(`\bCHECK_ARGS\(([^)]*)\)`)
	// checkSecretRe 匹配 CHECK_SECRET()。
	checkSecretRe = regexp.MustCompile(`\bCHECK_SECRET\(\)`)
	// constPathRe 匹配 static constexpr char 名字[] = "路径" 与 const string 名字 = "路径" 两种路径常量。
	constPathRe = regexp.MustCompile(`(?:constexpr|const)\s+(?:char\s+([A-Za-z_]\w*)\s*\[\s*\]|(?:std::)?string\s+([A-Za-z_]\w*))\s*=\s*"([^"]*)"`)
	// argIndexRe 匹配 allArgs["名字"]，后面可能跟 .as<类型>()。
	argIndexRe = regexp.MustCompile(`\ballArgs\s*\[\s*"([^"]+)"\s*\](?:\s*\.\s*as<\s*([A-Za-z_:0-9 ]+?)\s*>)?`)
	// argMethodRe 匹配 allArgs.hasKey("名字")、allArgs.find("名字") 这类按名字查参数的写法。
	argMethodRe = regexp.MustCompile(`\ballArgs\s*\.\s*(?:hasKey|find|count|get)\s*\(\s*"([^"]+)"`)
)

// Check 是处理体里的一处 CHECK_ARGS 调用。
type Check struct {
	// Names 是括号里的参数名，按书写顺序。
	Names []string
	// Text 是括号里的原文，空白规整成单个空格：上游用宏的 # 运算符把它原样写进错误信息。
	Text string
}

// ParamHint 是处理体里读取的一个参数，Kind 来自 .as<类型>() 的推断，没有推断依据时是字符串。
type ParamHint struct {
	Name string
	Kind Kind
}

// Extracted 是从 WebApi.cpp 里抽到的一个接口。
type Extracted struct {
	// Path 是注册的路径，如 /index/api/getMediaList。
	Path string
	// Name 是去掉 /index/api/ 前缀后的名字；根路径 /index/ 叫 index。
	Name string
	// Style 是传参风格。
	Style Style
	// Secret 为 true 表示处理体里直接调用了 CHECK_SECRET()；通过共用 lambda 间接检查的（getApiList）抽不到，由规格表补写。
	Secret bool
	// Checks 是处理体里所有 CHECK_ARGS 调用，按出现顺序。
	Checks []Check
	// Params 是处理体直接读取的参数：先是各 CHECK_ARGS 里的名字，其余按名字升序。
	Params []ParamHint
	// Guard 是注册处外层的预处理条件；同一路径注册多次时用 " || " 连接各处的条件。
	Guard string
	// Line 是第一次注册所在的行号。
	Line int
}

// ExtractAPIs 扫描 WebApi.cpp 的文本，返回每个不同路径的接口（按路径升序）。
// 重复注册同一路径（restartServer 按平台各注册一次）会合并；找不到任何注册、处理体括号不配对、路径常量没定义都返回错误。
func ExtractAPIs(src string) ([]Extracted, error) {
	kinds := classifyBytes(src)
	guards := guardsByLine(src, kinds)
	consts := pathConstants(src, kinds)
	var out []Extracted
	for _, m := range codeMatches(registerRe, src, kinds, 0, len(src)) {
		ex, err := parseRegistration(src, kinds, m, consts)
		if err != nil {
			return nil, errorAt(src, m[0], err)
		}
		ex.Guard = guards[ex.Line-1]
		out = mergeExtracted(out, ex)
	}
	if len(out) == 0 {
		return nil, errors.New("没有找到任何 api_regist 注册")
	}
	slices.SortFunc(out, func(a, b Extracted) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// codeMatches 在 src[from:to) 里找正则匹配，丢掉起点不在代码里（落在注释或字符串里）的匹配；
// 返回的下标已经换算成相对整个 src 的位置。
func codeMatches(re *regexp.Regexp, src string, kinds []byte, from, to int) [][]int {
	var out [][]int
	for _, m := range re.FindAllStringSubmatchIndex(src[from:to], -1) {
		for i := range m {
			if m[i] >= 0 {
				m[i] += from
			}
		}
		if kinds[m[0]] == byteCode {
			out = append(out, m)
		}
	}
	return out
}

// pathConstants 收集形如 static constexpr char delete_webrtc_url[] = "/index/api/delete_webrtc"; 的路径常量。
func pathConstants(src string, kinds []byte) map[string]string {
	consts := map[string]string{}
	for _, m := range codeMatches(constPathRe, src, kinds, 0, len(src)) {
		nameAt := m[2:4]
		if m[2] < 0 {
			nameAt = m[4:6]
		}
		consts[src[nameAt[0]:nameAt[1]]] = src[m[6]:m[7]]
	}
	return consts
}

// parseRegistration 解析一处 api_regist：路径、处理函数类型、处理体里的参数与检查。
func parseRegistration(src string, kinds []byte, m []int, consts map[string]string) (Extracted, error) {
	path, err := registeredPath(src, m, consts)
	if err != nil {
		return Extracted{}, err
	}
	open, closeAt, err := handlerBody(src, kinds, m[1])
	if err != nil {
		return Extracted{}, fmt.Errorf("%s 的处理体: %w", path, err)
	}
	style, err := handlerStyle(src[m[1]:open])
	if err != nil {
		return Extracted{}, fmt.Errorf("%s: %w", path, err)
	}
	ex := Extracted{Path: path, Name: nameOfPath(path), Style: style, Line: lineOf(src, m[0])}
	ex.Secret = len(codeMatches(checkSecretRe, src, kinds, open, closeAt)) > 0
	ex.Checks = findChecks(src, kinds, open, closeAt)
	ex.Params = findParams(src, kinds, open, closeAt, ex.Checks)
	return ex, nil
}

// registeredPath 取出注册的路径：字符串字面量直接用，标识符从路径常量表里查。
func registeredPath(src string, m []int, consts map[string]string) (string, error) {
	if m[2] >= 0 {
		return src[m[2]:m[3]], nil
	}
	name := src[m[4]:m[5]]
	path, ok := consts[name]
	if !ok {
		return "", fmt.Errorf("路径常量 %s 没有定义", name)
	}
	return path, nil
}

// nameOfPath 把路径换成接口名：去掉 /index/api/ 前缀，根路径 /index/ 叫 index。
func nameOfPath(path string) string {
	if path == rootAPIPath {
		return rootAPIName
	}
	return strings.TrimPrefix(path, apiPathPrefix)
}

// handlerBody 从 from 起找 lambda 的函数体：第一个代码里的 {，返回它和配对的 } 的位置。
// 在遇到 { 之前先遇到分号说明注册没有写函数体，报错。
func handlerBody(src string, kinds []byte, from int) (open, closeAt int, err error) {
	for j := from; j < len(src); j++ {
		if kinds[j] != byteCode {
			continue
		}
		switch src[j] {
		case '{':
			closeAt, err = matchClose(src, kinds, j, '{', '}')
			return j, closeAt, err
		case ';':
			return 0, 0, errors.New("注册后面没有函数体")
		}
	}
	return 0, 0, errors.New("注册后面没有函数体")
}

// handlerStyle 从 lambda 的参数表里认出传参风格。
func handlerStyle(head string) (Style, error) {
	m := argsKindRe.FindStringSubmatch(head)
	if m == nil {
		return "", errors.New("参数表里没有 API_ARGS_MAP、API_ARGS_JSON 或 API_ARGS_STRING")
	}
	switch m[1] {
	case "MAP":
		return StyleMap, nil
	case "JSON":
		return StyleJSON, nil
	}
	return StyleString, nil
}

// findChecks 收集处理体里所有 CHECK_ARGS 调用的名字和原文。
func findChecks(src string, kinds []byte, open, closeAt int) []Check {
	var out []Check
	for _, m := range codeMatches(checkArgsRe, src, kinds, open, closeAt) {
		text := strings.Join(strings.Fields(src[m[2]:m[3]]), " ")
		out = append(out, Check{Names: QuotedNames(text), Text: text})
	}
	return out
}

// findParams 收集处理体读取的参数：CHECK_ARGS 里的名字排在前面（按出现顺序），其余按名字升序；
// 同一个参数的类型取第一个能推断出具体类型的 as<T>()。
func findParams(src string, kinds []byte, open, closeAt int, checks []Check) []ParamHint {
	kindOf := map[string]Kind{}
	for _, m := range codeMatches(argIndexRe, src, kinds, open, closeAt) {
		name := src[m[2]:m[3]]
		k := KindString
		if m[4] >= 0 {
			k = kindOfCxxType(src[m[4]:m[5]])
		}
		if old, seen := kindOf[name]; !seen || old == KindString {
			kindOf[name] = k
		}
	}
	for _, m := range codeMatches(argMethodRe, src, kinds, open, closeAt) {
		if _, seen := kindOf[src[m[2]:m[3]]]; !seen {
			kindOf[src[m[2]:m[3]]] = KindString
		}
	}
	return orderParams(kindOf, checks)
}

// orderParams 把参数排成稳定的顺序：先是 CHECK_ARGS 里的名字，再是其余的按名字升序。
func orderParams(kindOf map[string]Kind, checks []Check) []ParamHint {
	var out []ParamHint
	done := map[string]bool{}
	add := func(name string) {
		if !done[name] {
			done[name] = true
			k := kindOf[name]
			if k == "" {
				k = KindString
			}
			out = append(out, ParamHint{Name: name, Kind: k})
		}
	}
	for _, c := range checks {
		for _, n := range c.Names {
			add(n)
		}
	}
	for _, n := range slices.Sorted(maps.Keys(kindOf)) {
		add(n)
	}
	return out
}

// kindOfCxxType 把 as<T>() 里的 C++ 类型换成参数类型；认不出的当字符串。
func kindOfCxxType(t string) Kind {
	t = strings.Join(strings.Fields(strings.TrimPrefix(strings.TrimSpace(t), "std::")), " ")
	switch t {
	case "bool":
		return KindBool
	case "float", "double":
		return KindFloat
	case "int", "short", "long", "long long", "int8_t", "int16_t", "int32_t", "int64_t", "ssize_t":
		return KindInt
	case "unsigned", "unsigned int", "unsigned short", "unsigned long", "unsigned long long",
		"uint8_t", "uint16_t", "uint32_t", "uint64_t", "size_t":
		return KindUint
	}
	return KindString
}

// mergeExtracted 把一处注册并入结果：路径已经有了就合并（检查、参数取并集，条件用 || 连接），否则追加。
func mergeExtracted(list []Extracted, ex Extracted) []Extracted {
	i := slices.IndexFunc(list, func(e Extracted) bool { return e.Path == ex.Path })
	if i < 0 {
		return append(list, ex)
	}
	cur := &list[i]
	cur.Secret = cur.Secret || ex.Secret
	for _, c := range ex.Checks {
		if !slices.ContainsFunc(cur.Checks, func(o Check) bool { return o.Text == c.Text }) {
			cur.Checks = append(cur.Checks, c)
		}
	}
	for _, p := range ex.Params {
		if !slices.ContainsFunc(cur.Params, func(o ParamHint) bool { return o.Name == p.Name }) {
			cur.Params = append(cur.Params, p)
		}
	}
	cur.Guard = joinGuard(cur.Guard, ex.Guard)
	return list
}

// joinGuard 合并同一路径两处注册的条件：相同就保留；有一处没有条件说明总是会编进去，合并后无条件；否则用 || 连接。
func joinGuard(a, b string) string {
	switch {
	case a == b:
		return a
	case a == "" || b == "":
		return ""
	}
	return a + " || " + b
}
