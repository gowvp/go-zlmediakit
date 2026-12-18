package harness

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// 规则作用位置的内部编码。
const (
	whereBody   = 'b'
	whereHeader = 'h'
	whereStdout = 'o'
	whereStderr = 'e'
)

// ignoredPlaceholderFmt 是 Shape 规则通过后写进金样的占位符格式，%s 是 Tag。
const ignoredPlaceholderFmt = "<ignored:%s>"

// Where 标明规则作用的位置；头规则用 InHeader 构造。
type Where struct {
	kind   byte
	header string
}

// InBody 表示规则作用于响应体、Hook 请求体或文件内容。
var InBody = Where{kind: whereBody}

// InStdout 表示规则作用于命令行的标准输出。
var InStdout = Where{kind: whereStdout}

// InStderr 表示规则作用于命令行的标准错误。
var InStderr = Where{kind: whereStderr}

// InHeader 构造作用于某个 HTTP 头的规则位置，头名不区分大小写。
func InHeader(name string) Where {
	return Where{kind: whereHeader, header: name}
}

// String 返回位置的可读写法，写进错误信息里指出是哪条规则。
func (w Where) String() string {
	switch w.kind {
	case whereBody:
		return "InBody"
	case whereHeader:
		return fmt.Sprintf("InHeader(%q)", w.header)
	case whereStdout:
		return "InStdout"
	case whereStderr:
		return "InStderr"
	}
	return "未设置位置"
}

// Rule 描述金样规范化时对某处取值的替换方式，用来承认“这里每次运行都不一样，但形状固定”。
// Equals 与 Shape 必须二选一；Path 与 Regex 至多设一个（都不设表示整个值）。
type Rule struct {
	// In 是规则作用的位置。
	In Where
	// Path 是 JSON 路径，只用于 InBody；语法见 parseJSONPath。
	Path string
	// Regex 用第 1 个捕获组圈出被替换的部分，没有捕获组时用整个匹配，替换所有匹配。
	Regex string
	// Equals 要求取值等于它展开 {{变量}} 之后的结果，金样里保存未展开的原文。
	Equals string
	// Shape 是整串匹配的正则，通过后金样里保存 <ignored:Tag>。
	Shape string
	// Tag 是 Shape 的标签，只含小写字母、数字和下划线。
	Tag string
	// Reason 写给金样审查者：为什么这里允许随运行变化。
	Reason string
	// Optional 为 true 表示这条规则允许一个值都没命中（比如接口只在成功时才返回这个字段）；
	// 命中的值仍然照常校验和替换，没命中就保留原文，原文和金样里的占位符对不上时照样报出差异。
	Optional bool
}

// HTTPDateShape 是 HTTP-date 的形状正则（不含外层锚点），内置 Date 规则和 Set-Cookie 的 expires 规则共用。
const HTTPDateShape = `(?:[A-Za-z]{3}, (?:[0-9]{2} [A-Za-z][a-z]{2}|[A-Za-z][a-z]{2} [0-9]{1,2}) [0-9]{4} [0-9]{2}:[0-9]{2}:[0-9]{2} GMT)`

// httpDateShapeRE 是整串匹配 HTTPDateShape 的编译结果。
var httpDateShapeRE = regexp.MustCompile(`^` + HTTPDateShape + `$`)

// tagRe 限定 Shape 的标签写法，保证占位符形状固定。
var tagRe = regexp.MustCompile(`^[a-z0-9_]+$`)

// compiledRule 是校验并编译过的规则，同一条规则只编译一次；n 是它在调用方列表里的序号（从 1 起），
// 报错时用来指出是哪一条。
type compiledRule struct {
	Rule
	n     int
	shape *regexp.Regexp
	regex *regexp.Regexp
}

// compileRules 校验并编译一组规则，任何一条不合法就返回指出序号的错误。
func compileRules(rules []Rule) ([]compiledRule, error) {
	out := make([]compiledRule, 0, len(rules))
	for i, r := range rules {
		c, err := compileRule(i+1, r)
		if err != nil {
			return nil, fmt.Errorf("规则 #%d: %w", i+1, err)
		}
		out = append(out, c)
	}
	return out, nil
}

// compileRule 校验单条规则的字段组合并编译其中的正则。
func compileRule(n int, r Rule) (compiledRule, error) {
	if err := validateRuleFields(r); err != nil {
		return compiledRule{}, err
	}
	c := compiledRule{Rule: r, n: n}
	if r.Shape != "" {
		// 先单独编译用户写的正则，报错时才不会带上外层包装；包装只用来保证整串匹配。
		if _, err := regexp.Compile(r.Shape); err != nil {
			return compiledRule{}, fmt.Errorf("Shape 正则非法: %w", err)
		}
		re, err := regexp.Compile(`^(?:` + r.Shape + `)$`)
		if err != nil {
			return compiledRule{}, fmt.Errorf("Shape 正则无法整串匹配: %w", err)
		}
		c.shape = re
	}
	if r.Regex != "" {
		re, err := regexp.Compile(r.Regex)
		if err != nil {
			return compiledRule{}, fmt.Errorf("Regex 非法: %w", err)
		}
		c.regex = re
	}
	return c, nil
}

// validateRuleFields 检查规则字段之间的组合是否合法，不编译正则。
func validateRuleFields(r Rule) error {
	if strings.TrimSpace(r.Reason) == "" {
		return fmt.Errorf("缺少 Reason")
	}
	if err := validateRuleWhere(r); err != nil {
		return err
	}
	if (r.Equals == "") == (r.Shape == "") {
		return fmt.Errorf("必须且只能指定 Equals 或 Shape 之一")
	}
	if r.Shape != "" && !tagRe.MatchString(r.Tag) {
		return fmt.Errorf("Shape 的 Tag 必须只含小写字母、数字和下划线，实际是 %q", r.Tag)
	}
	if r.Equals != "" && r.Tag != "" {
		return fmt.Errorf("Tag 只用于 Shape，Equals 规则不能设置 Tag")
	}
	return nil
}

// validateRuleWhere 检查作用位置与 Path、Regex 的搭配：Path 只能配 InBody，二者不能同时设。
func validateRuleWhere(r Rule) error {
	switch r.In.kind {
	case whereBody, whereStdout, whereStderr:
	case whereHeader:
		if !validHTTPHeaderName(r.In.header) {
			return fmt.Errorf("InHeader 的头名不合法: %q", r.In.header)
		}
	default:
		return fmt.Errorf("缺少作用位置 In")
	}
	if r.Path != "" && r.Regex != "" {
		return fmt.Errorf("Path 与 Regex 不能同时设置")
	}
	if r.Path != "" {
		if r.In.kind != whereBody {
			return fmt.Errorf("Path 只能用于 InBody，当前是 %s", r.In)
		}
		if _, err := parseJSONPath(r.Path); err != nil {
			return fmt.Errorf("Path 非法: %w", err)
		}
	}
	return nil
}

// checkRuleKinds 检查规则的作用位置是否都适用于当前观测，allowed 是允许的位置编码；
// 不适用的规则永远不会被执行，必须当场报错而不是悄悄忽略。
func checkRuleKinds(rules []compiledRule, obsKind string, allowed ...byte) error {
	for _, r := range rules {
		if !slices.Contains(allowed, r.In.kind) {
			return fmt.Errorf("规则 #%d 的作用位置 %s 不适用于 %s 观测", r.n, r.In, obsKind)
		}
	}
	return nil
}

// checkValue 检查一个取值是否满足规则，通过时返回写进金样的占位文本：
// Equals 返回未展开的原文，Shape 返回 <ignored:Tag>。
func checkValue(actual string, r compiledRule, vars *varTable) (string, error) {
	if r.Equals != "" {
		want, err := vars.expand(r.Equals)
		if err != nil {
			return "", err
		}
		if actual != want {
			return "", fmt.Errorf("期望 %q, 实际 %q（规则原因: %s）", want, actual, r.Reason)
		}
		return r.Equals, nil
	}
	if !r.shape.MatchString(actual) {
		return "", fmt.Errorf("实际 %q 不匹配 Shape %q（规则原因: %s）", actual, r.Shape, r.Reason)
	}
	return fmt.Sprintf(ignoredPlaceholderFmt, r.Tag), nil
}

// applyTextRules 对一段文本施加作用位置为 kind 的规则：规则按顺序依次执行，
// 取值不满足或没有命中任何值都返回错误。
func applyTextRules(text []byte, rules []compiledRule, kind byte, vars *varTable) ([]byte, error) {
	out := slices.Clone(text)
	for _, r := range rules {
		if r.In.kind != kind {
			continue
		}
		next, hits, err := applyTextRule(out, r, vars)
		if err != nil {
			return nil, fmt.Errorf("规则 #%d（%s）: %w", r.n, r.In, err)
		}
		if hits == 0 && !r.Optional {
			return nil, fmt.Errorf("规则 #%d（%s）没有命中任何值（规则原因: %s）", r.n, r.In, r.Reason)
		}
		out = next
	}
	return out, nil
}

// applyTextRule 按规则的定位方式（Regex、Path 或整个值）替换文本，返回新文本和命中个数。
func applyTextRule(text []byte, r compiledRule, vars *varTable) ([]byte, int, error) {
	switch {
	case r.regex != nil:
		return applyRegexRule(text, r, vars)
	case r.Path != "":
		return applyPathRule(text, r, vars)
	}
	placeholder, err := checkValue(string(text), r, vars)
	if err != nil {
		return nil, 0, err
	}
	return []byte(placeholder), 1, nil
}

// applyRegexRule 把正则每次匹配里的第 1 个捕获组（没有捕获组就用整个匹配）换成占位文本；
// 捕获组没有参与的那次匹配不算命中。
func applyRegexRule(text []byte, r compiledRule, vars *varTable) ([]byte, int, error) {
	var spans []valueSpan
	var repls []string
	for _, loc := range r.regex.FindAllSubmatchIndex(text, -1) {
		start, end := loc[0], loc[1]
		if len(loc) >= 4 {
			start, end = loc[2], loc[3]
		}
		if start < 0 {
			continue
		}
		placeholder, err := checkValue(string(text[start:end]), r, vars)
		if err != nil {
			return nil, 0, fmt.Errorf("正则 %q 匹配到的值: %w", r.Regex, err)
		}
		spans = append(spans, valueSpan{start: start, end: end})
		repls = append(repls, placeholder)
	}
	return spliceSpans(text, spans, repls), len(spans), nil
}

// applyPathRule 把 JSON 路径定位到的每个标量换成占位字符串。数字、布尔、null 也写成带引号的字符串，
// 这样规范化后的文本仍然是合法 JSON；其余字节（键序、缩进、换行）一概不动。
func applyPathRule(text []byte, r compiledRule, vars *varTable) ([]byte, int, error) {
	spans, err := locateJSONValues(text, r.Path)
	if err != nil {
		return nil, 0, fmt.Errorf("路径 %s: %w", r.Path, err)
	}
	repls := make([]string, len(spans))
	for i, sp := range spans {
		actual, err := scalarText(text, sp)
		if err != nil {
			return nil, 0, fmt.Errorf("路径 %s: %w", r.Path, err)
		}
		placeholder, err := checkValue(actual, r, vars)
		if err != nil {
			return nil, 0, fmt.Errorf("路径 %s: %w", r.Path, err)
		}
		repls[i] = jsonQuote(placeholder)
	}
	out := spliceSpans(text, spans, repls)
	if len(spans) > 0 && !json.Valid(out) {
		return nil, 0, fmt.Errorf("路径 %s: 替换后不是合法 JSON", r.Path)
	}
	return out, len(spans), nil
}

// spliceSpans 一次性把按位置升序且互不重叠的区间换成对应的文本。
func spliceSpans(text []byte, spans []valueSpan, repls []string) []byte {
	var out []byte
	prev := 0
	for i, sp := range spans {
		out = append(out, text[prev:sp.start]...)
		out = append(out, repls[i]...)
		prev = sp.end
	}
	return append(out, text[prev:]...)
}

// jsonQuote 把字符串写成 JSON 字符串字面量：只转义引号、反斜杠和控制字符，
// 不转义 <、>、&，非 ASCII 字符原样保留，让金样保持可读。
func jsonQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20:
			b.WriteString(`\u00` + strconv.FormatInt(int64(r)+0x100, 16)[1:])
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// applyHeaderRules 对头列表施加头规则：规则作用于所有同名头，取值不满足或一个同名头都没命中都返回错误。
func applyHeaderRules(headers []Header, rules []compiledRule, vars *varTable) ([]Header, error) {
	out := slices.Clone(headers)
	for _, r := range rules {
		if r.In.kind != whereHeader {
			continue
		}
		hits := 0
		for i := range out {
			if !strings.EqualFold(out[i].Name, r.In.header) {
				continue
			}
			value, n, err := applyTextRule([]byte(out[i].Value), r, vars)
			if err != nil {
				return nil, fmt.Errorf("规则 #%d（%s）: %w", r.n, r.In, err)
			}
			out[i].Value = string(value)
			hits += n
		}
		if hits == 0 && !r.Optional {
			return nil, fmt.Errorf("规则 #%d（%s）没有命中任何头（规则原因: %s）", r.n, r.In, r.Reason)
		}
	}
	return out, nil
}

// normalizeResponseHeaders 施加内置规则：响应头 Date 必须是 HTTP-date 形状，金样里统一存 <ignored:date>；
// 没有 Date 头不报错。
func normalizeResponseHeaders(headers []Header) ([]Header, error) {
	out := slices.Clone(headers)
	for i := range out {
		if !strings.EqualFold(out[i].Name, "Date") {
			continue
		}
		if !httpDateShapeRE.MatchString(out[i].Value) {
			return nil, fmt.Errorf("内置规则: 响应头 Date 的值 %q 不是 HTTP-date 形状", out[i].Value)
		}
		out[i].Value = fmt.Sprintf(ignoredPlaceholderFmt, "date")
	}
	return out, nil
}
