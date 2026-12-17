package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"unicode"
)

const maxJSONPathLen = 256

type segKind int

const (
	segKey segKind = iota
	segIndex
	segStar
)

// pathSeg 是 JSON 路径的一段，解析结果只供定位器内部使用。
type pathSeg struct {
	kind  segKind
	key   string
	index int
}

// valueSpan 指向原始 JSON 文本里某个值的字节区间，含两端引号或数字字面量整体。
type valueSpan struct {
	start, end int
}

// parseJSONPath 把规格里的路径语法解析成分段列表；超长或语法错误返回带位置说明的错误。
func parseJSONPath(path string) ([]pathSeg, error) {
	if len(path) == 0 {
		return nil, fmt.Errorf("JSON 路径不能为空")
	}
	if len(path) > maxJSONPathLen {
		return nil, fmt.Errorf("JSON 路径过长（位置 0）")
	}
	return parseJSONPathRest(path)
}

// parseJSONPathRest 在长度校验通过后解析路径分段。
func parseJSONPathRest(path string) ([]pathSeg, error) {
	var segs []pathSeg
	i := 0
	for i < len(path) {
		if path[i] == '.' {
			if len(segs) == 0 {
				return nil, fmt.Errorf("JSON 路径不能以 . 开头（位置 %d）", i)
			}
			i++
			seg, ni, err := parseKeySeg(path, i)
			if err != nil {
				return nil, err
			}
			segs = append(segs, seg)
			i = ni
			continue
		}
		switch path[i] {
		case '[':
			seg, ni, err := parseBracketSeg(path, i)
			if err != nil {
				return nil, err
			}
			segs = append(segs, seg)
			i = ni
		default:
			seg, ni, err := parseKeySeg(path, i)
			if err != nil {
				return nil, err
			}
			segs = append(segs, seg)
			i = ni
		}
	}
	return segs, nil
}

// parseKeySeg 读取 .key 形式或首段 key 的标识符。
func parseKeySeg(path string, i int) (pathSeg, int, error) {
	j := i
	for j < len(path) && isPathKeyChar(path[j]) {
		j++
	}
	if j == i {
		return pathSeg{}, i, fmt.Errorf("JSON 路径语法错误（位置 %d）", i)
	}
	return pathSeg{kind: segKey, key: path[i:j]}, j, nil
}

// 判断点分路径段里的键名字符是否允许。
func isPathKeyChar(c byte) bool {
	return c == '_' || c == '-' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// parseBracketSeg 解析 [N]、[*] 或 ["键名"] 分段。
func parseBracketSeg(path string, i int) (pathSeg, int, error) {
	if path[i] != '[' {
		return pathSeg{}, i, fmt.Errorf("JSON 路径语法错误（位置 %d）", i)
	}
	if i+1 < len(path) && path[i+1] == '"' {
		return parseQuotedKeySeg(path, i)
	}
	if i+1 < len(path) && path[i+1] == '*' {
		if i+2 >= len(path) || path[i+2] != ']' {
			return pathSeg{}, i, fmt.Errorf("JSON 路径语法错误（位置 %d）", i)
		}
		return pathSeg{kind: segStar}, i + 3, nil
	}
	j := i + 1
	for j < len(path) && unicode.IsDigit(rune(path[j])) {
		j++
	}
	if j == i+1 || j >= len(path) || path[j] != ']' {
		return pathSeg{}, i, fmt.Errorf("JSON 路径语法错误（位置 %d）", i)
	}
	n, err := strconv.Atoi(path[i+1 : j])
	if err != nil || n < 0 {
		return pathSeg{}, i, fmt.Errorf("JSON 路径下标非法（位置 %d）", i)
	}
	return pathSeg{kind: segIndex, index: n}, j + 1, nil
}

// parseQuotedKeySeg 解析 ["任意键"]，内部支持 JSON 风格转义。
func parseQuotedKeySeg(path string, i int) (pathSeg, int, error) {
	key, ni, err := decodeJSONStringLiteral(path, i+1)
	if err != nil {
		return pathSeg{}, i, err
	}
	if ni >= len(path) || path[ni] != ']' {
		return pathSeg{}, i, fmt.Errorf("JSON 路径缺少 ]（位置 %d）", ni)
	}
	return pathSeg{kind: segKey, key: key}, ni + 1, nil
}

// decodeJSONStringLiteral 从 path[i]（调用方保证它是起始引号）处解码 JSON 字符串，返回内容和结束下标。
func decodeJSONStringLiteral(path string, i int) (string, int, error) {
	var buf bytes.Buffer
	i++
	for i < len(path) {
		c := path[i]
		if c == '"' {
			return buf.String(), i + 1, nil
		}
		if c != '\\' {
			buf.WriteByte(c)
			i++
			continue
		}
		if i+1 >= len(path) {
			return "", i, fmt.Errorf("JSON 路径转义不完整（位置 %d）", i)
		}
		esc := path[i+1]
		switch esc {
		case '"', '\\', '/':
			buf.WriteByte(esc)
		case 'n':
			buf.WriteByte('\n')
		case 't':
			buf.WriteByte('\t')
		case 'r':
			buf.WriteByte('\r')
		default:
			return "", i, fmt.Errorf("JSON 路径转义不支持 %q（位置 %d）", esc, i)
		}
		i += 2
	}
	return "", i, fmt.Errorf("JSON 路径字符串未闭合（位置 %d）", i)
}

// locateJSONValues 在原始 JSON 字节上按路径找出所有值的字节区间，[*] 可返回多个区间。
func locateJSONValues(raw []byte, path string) ([]valueSpan, error) {
	segs, err := parseJSONPath(path)
	if err != nil {
		return nil, err
	}
	root, err := scanJSONValue(raw, 0)
	if err != nil {
		return nil, err
	}
	return locateFromValue(raw, root, segs)
}

// 从已解析的 JSON 值节点继续定位路径下一段。
func locateFromValue(raw []byte, cur jval, segs []pathSeg) ([]valueSpan, error) {
	if len(segs) == 0 {
		return []valueSpan{{start: cur.start, end: cur.end}}, nil
	}
	seg := segs[0]
	rest := segs[1:]
	switch seg.kind {
	case segKey:
		obj, ok := cur.asObject(raw)
		if !ok {
			return nil, fmt.Errorf("路径需要对象")
		}
		child, ok := obj.findKey(raw, seg.key)
		if !ok {
			return nil, nil
		}
		return locateFromValue(raw, child, rest)
	case segIndex:
		arr, ok := cur.asArray(raw)
		if !ok {
			return nil, fmt.Errorf("路径需要数组")
		}
		if seg.index >= len(arr.items) {
			return nil, fmt.Errorf("数组下标 %d 越界", seg.index)
		}
		return locateFromValue(raw, arr.items[seg.index], rest)
	case segStar:
		return locateJSONStar(raw, cur, rest)
	default:
		return nil, fmt.Errorf("未知路径分段")
	}
}

// locateJSONStar 对数组执行 [*] 路径并合并子路径定位结果。
func locateJSONStar(raw []byte, cur jval, rest []pathSeg) ([]valueSpan, error) {
	arr, ok := cur.asArray(raw)
	if !ok {
		return nil, fmt.Errorf("路径需要数组")
	}
	var spans []valueSpan
	for _, item := range arr.items {
		ss, err := locateFromValue(raw, item, rest)
		if err != nil {
			continue
		}
		spans = append(spans, ss...)
	}
	return spans, nil
}

// scalarText 把 JSON 值的字节区间取成可比较的文本：字符串取解码后的内容，
// 数字、布尔、null 取原文；对象和数组不是标量，返回错误。
func scalarText(raw []byte, span valueSpan) (string, error) {
	val := bytes.TrimSpace(raw[span.start:span.end])
	if len(val) == 0 {
		return "", fmt.Errorf("值为空")
	}
	switch val[0] {
	case '{', '[':
		return "", fmt.Errorf("指向的是对象或数组，只能作用于字符串、数字、布尔或 null")
	case '"':
		var s string
		if err := json.Unmarshal(val, &s); err != nil {
			return "", fmt.Errorf("字符串解码失败: %w", err)
		}
		return s, nil
	}
	return string(val), nil
}

// jsonScalarAtPath 读取路径上唯一的标量并转成字符串，供 Case.JSONString 串联请求；
// 路径没有命中、命中多个或命中的不是标量都返回 false。
func jsonScalarAtPath(raw []byte, path string) (string, bool) {
	spans, err := locateJSONValues(raw, path)
	if err != nil || len(spans) != 1 {
		return "", false
	}
	s, err := scalarText(raw, spans[0])
	if err != nil {
		return "", false
	}
	return s, true
}

// jval 描述 JSON 值在 raw 中的切片边界，供扫描器导航。
type jval struct{ start, end int }

type (
	jobject struct{ pairs []jpair }
	jpair   struct {
		keyStart, keyEnd int
		val              jval
	}
)
type jarray struct{ items []jval }

// asObject 把值节点解析成对象键值对视图。
func (v jval) asObject(raw []byte) (jobject, bool) {
	s := bytes.TrimSpace(raw[v.start:v.end])
	if !bytes.HasPrefix(s, []byte("{")) {
		return jobject{}, false
	}
	obj, err := parseObject(raw, v.start, v.end)
	if err != nil {
		return jobject{}, false
	}
	return obj, true
}

// asArray 把值节点解析成数组元素视图。
func (v jval) asArray(raw []byte) (jarray, bool) {
	s := bytes.TrimSpace(raw[v.start:v.end])
	if !bytes.HasPrefix(s, []byte("[")) {
		return jarray{}, false
	}
	arr, err := parseArray(raw, v.start, v.end)
	if err != nil {
		return jarray{}, false
	}
	return arr, true
}

// findKey 在对象里按解码后的键名查找子值。
func (o jobject) findKey(raw []byte, key string) (jval, bool) {
	for _, p := range o.pairs {
		var name string
		if err := json.Unmarshal(bytes.TrimSpace(raw[p.keyStart:p.keyEnd]), &name); err == nil && name == key {
			return p.val, true
		}
	}
	return jval{}, false
}

// scanJSONValue 从 i 起扫描一个完整 JSON 值并返回其边界。
func scanJSONValue(raw []byte, i int) (jval, error) {
	i = skipWS(raw, i)
	if i >= len(raw) {
		return jval{}, fmt.Errorf("意外的 JSON 结束")
	}
	start := i
	switch raw[i] {
	case '{':
		end, err := scanObjectEnd(raw, i)
		if err != nil {
			return jval{}, err
		}
		return jval{start: start, end: end}, nil
	case '[':
		end, err := scanArrayEnd(raw, i)
		if err != nil {
			return jval{}, err
		}
		return jval{start: start, end: end}, nil
	case '"':
		end, err := scanStringEnd(raw, i)
		if err != nil {
			return jval{}, err
		}
		return jval{start: start, end: end}, nil
	default:
		end, err := scanLiteralEnd(raw, i)
		if err != nil {
			return jval{}, err
		}
		return jval{start: start, end: end}, nil
	}
}

// 扫描 JSON 对象并取得各键值的字节区间。
func parseObject(raw []byte, start, end int) (jobject, error) {
	var pairs []jpair
	i := start + 1
	for {
		i = skipWS(raw, i)
		if i >= end || raw[i] == '}' {
			break
		}
		pair, next, done, err := parseObjectPair(raw, i, end)
		if err != nil {
			return jobject{}, err
		}
		pairs = append(pairs, pair)
		if done {
			break
		}
		i = next
	}
	return jobject{pairs: pairs}, nil
}

// parseObjectPair 解析对象里的一个键值对并返回下一位置。
func parseObjectPair(raw []byte, i, end int) (jpair, int, bool, error) {
	keyStart := i
	ke, err := scanStringEnd(raw, i)
	if err != nil {
		return jpair{}, i, false, err
	}
	i = skipWS(raw, ke)
	if i >= end || raw[i] != ':' {
		return jpair{}, i, false, fmt.Errorf("对象缺少冒号")
	}
	i = skipWS(raw, i+1)
	val, err := scanJSONValue(raw, i)
	if err != nil {
		return jpair{}, i, false, err
	}
	pair := jpair{keyStart: keyStart, keyEnd: ke, val: val}
	i = skipWS(raw, val.end)
	if i >= end {
		return jpair{}, i, false, fmt.Errorf("对象未闭合")
	}
	if raw[i] == '}' {
		return pair, i, true, nil
	}
	if raw[i] == ',' {
		return pair, i + 1, false, nil
	}
	return jpair{}, i, false, fmt.Errorf("对象语法错误")
}

// 扫描 JSON 数组并取得各元素的字节区间。
func parseArray(raw []byte, start, end int) (jarray, error) {
	var items []jval
	i := start + 1
	for {
		i = skipWS(raw, i)
		if i >= end {
			return jarray{}, fmt.Errorf("数组未闭合")
		}
		if raw[i] == ']' {
			break
		}
		val, err := scanJSONValue(raw, i)
		if err != nil {
			return jarray{}, err
		}
		items = append(items, val)
		i = skipWS(raw, val.end)
		if i >= end {
			return jarray{}, fmt.Errorf("数组未闭合")
		}
		if raw[i] == ',' {
			i++
			continue
		}
		if raw[i] == ']' {
			break
		}
		return jarray{}, fmt.Errorf("数组语法错误")
	}
	return jarray{items: items}, nil
}

// 找到对象结束括号的位置。
func scanObjectEnd(raw []byte, i int) (int, error) {
	depth := 0
	inStr := false
	esc := false
	for j := i; j < len(raw); j++ {
		c := raw[j]
		if inStr {
			if esc {
				esc = false
				continue
			}
			if c == '\\' {
				esc = true
				continue
			}
			if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			continue
		}
		if c == '{' {
			depth++
			continue
		}
		if c == '}' {
			depth--
			if depth == 0 {
				return j + 1, nil
			}
		}
	}
	return 0, fmt.Errorf("对象未闭合")
}

// 找到数组结束括号的位置。
func scanArrayEnd(raw []byte, i int) (int, error) {
	depth := 0
	inStr := false
	esc := false
	for j := i; j < len(raw); j++ {
		c := raw[j]
		if inStr {
			if esc {
				esc = false
				continue
			}
			if c == '\\' {
				esc = true
				continue
			}
			if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			continue
		}
		if c == '[' {
			depth++
			continue
		}
		if c == ']' {
			depth--
			if depth == 0 {
				return j + 1, nil
			}
		}
	}
	return 0, fmt.Errorf("数组未闭合")
}

// 找到 JSON 字符串字面量的结束引号。
func scanStringEnd(raw []byte, i int) (int, error) {
	if i >= len(raw) || raw[i] != '"' {
		return 0, fmt.Errorf("字符串缺少起始引号")
	}
	esc := false
	for j := i + 1; j < len(raw); j++ {
		c := raw[j]
		if esc {
			esc = false
			continue
		}
		if c == '\\' {
			esc = true
			continue
		}
		if c == '"' {
			return j + 1, nil
		}
	}
	return 0, fmt.Errorf("字符串未闭合")
}

// 跳过数字、布尔或 null 字面量。
func scanLiteralEnd(raw []byte, i int) (int, error) {
	j := i
	for j < len(raw) && raw[j] != ',' && raw[j] != '}' && raw[j] != ']' && !unicode.IsSpace(rune(raw[j])) {
		j++
	}
	if j == i {
		return 0, fmt.Errorf("字面量为空")
	}
	return j, nil
}

// 跳过 JSON 空白字符。
func skipWS(raw []byte, i int) int {
	for i < len(raw) && unicode.IsSpace(rune(raw[i])) {
		i++
	}
	return i
}
