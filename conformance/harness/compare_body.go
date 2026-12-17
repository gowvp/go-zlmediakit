package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// maxDiffLineRunes 是差异信息里单行文本最多显示的字符数，超出的部分用省略号代替。
const maxDiffLineRunes = 80

// diffBody 比较两段内容，label 是“响应体”“请求体”“stdout”“内容”等。
// 两边都是合法 JSON 时先按路径逐值比对，值全相同但字节不同才报排版差异；
// 其余情况直接报第一处不同的行和列。
func diffBody(label string, want, got []byte) []string {
	if bytes.Equal(want, got) {
		return nil
	}
	wv, werr := decodeJSONValue(want)
	gv, gerr := decodeJSONValue(got)
	if werr != nil || gerr != nil {
		return []string{fmt.Sprintf("%s %s", label, describeTextDiff(want, got))}
	}
	var out []string
	walkJSON(&out, label, "", wv, gv)
	if len(out) == 0 {
		out = append(out, fmt.Sprintf("%s 排版差异: %s", label, describeTextDiff(want, got)))
	}
	return out
}

// decodeJSONValue 把文本解成一个 JSON 值，数字保留原文；空文本、多个值或语法错误都返回错误。
func decodeJSONValue(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("JSON 值后面有多余内容")
	}
	return v, nil
}

// walkJSON 递归比较两个 JSON 值，把每处不同追加进 out；path 用规则的路径语法写出位置。
func walkJSON(out *[]string, label, path string, want, got any) {
	switch w := want.(type) {
	case map[string]any:
		if g, ok := got.(map[string]any); ok {
			walkJSONObject(out, label, path, w, g)
			return
		}
	case []any:
		if g, ok := got.([]any); ok {
			walkJSONArray(out, label, path, w, g)
			return
		}
	default:
		// 期望是标量时，只有实际值写出来的 JSON 文本完全相同才算一样；对象和数组写出来永远不会等于标量。
		if marshalJSON(want) == marshalJSON(got) {
			return
		}
	}
	*out = append(*out, fmt.Sprintf("%s: 期望 %s, 实际 %s", joinDiffPath(label, path), renderJSON(want), renderJSON(got)))
}

// walkJSONObject 按键名排序比较两个对象：缺少的键、多出的键、同名键里的值。
func walkJSONObject(out *[]string, label, path string, want, got map[string]any) {
	keys := slices.Sorted(maps.Keys(want))
	for _, k := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		w, inWant := want[k]
		g, inGot := got[k]
		switch {
		case !inGot:
			*out = append(*out, fmt.Sprintf("%s 缺少键: %s", joinDiffPath(label, path), k))
		case !inWant:
			*out = append(*out, fmt.Sprintf("%s 多出键: %s", joinDiffPath(label, path), k))
		default:
			walkJSON(out, label, childKeyPath(path, k), w, g)
		}
	}
}

// walkJSONArray 比较两个数组：长度不同先报一行，再比较两边都有的下标。
func walkJSONArray(out *[]string, label, path string, want, got []any) {
	if len(want) != len(got) {
		*out = append(*out, fmt.Sprintf("%s 数组长度不同: 期望 %d, 实际 %d", joinDiffPath(label, path), len(want), len(got)))
	}
	for i := range min(len(want), len(got)) {
		walkJSON(out, label, fmt.Sprintf("%s[%d]", path, i), want[i], got[i])
	}
}

// joinDiffPath 把标签和路径连成差异信息的开头；路径为空（整个值）时只有标签。
func joinDiffPath(label, path string) string {
	if path == "" {
		return label
	}
	return label + " " + path
}

// childKeyPath 在路径后面追加一个对象键：键只含字母、数字、下划线和连字符时写 .key，否则写 ["key"]。
func childKeyPath(path, key string) string {
	if key != "" && strings.IndexFunc(key, func(r rune) bool { return r > 0x7f || !isPathKeyChar(byte(r)) }) < 0 {
		if path == "" {
			return key
		}
		return path + "." + key
	}
	return path + "[" + jsonQuote(key) + "]"
}

// marshalJSON 把解码后的值写成紧凑 JSON 文本，不转义 <、>、&，数字保持原文。
func marshalJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprintf("%v", v)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// renderJSON 把值写成紧凑 JSON 文本供差异信息显示，过长时截断。
func renderJSON(v any) string {
	return truncateRunes(marshalJSON(v))
}

// truncateRunes 把超过 maxDiffLineRunes 个字符的文本截成前 maxDiffLineRunes 个字符加省略号。
func truncateRunes(s string) string {
	r := []rune(s)
	if len(r) <= maxDiffLineRunes {
		return s
	}
	return string(r[:maxDiffLineRunes]) + "…"
}

// describeTextDiff 说明两段内容第一处不同的位置：行号和列号都从 1 起，列是该行内的字节偏移；
// 随后给出两边各自那一行（过长截断），其中一边已经结束时标明“内容到此结束”。
func describeTextDiff(want, got []byte) string {
	p := firstDiffIndex(want, got)
	line := 1 + bytes.Count(want[:p], []byte("\n"))
	col := p - (bytes.LastIndexByte(want[:p], '\n') + 1) + 1
	return fmt.Sprintf("第 %d 行第 %d 列起不同: 期望 %s, 实际 %s", line, col, describeLineAt(want, p), describeLineAt(got, p))
}

// firstDiffIndex 返回两段内容第一个不同字节的位置；一段是另一段的前缀时返回较短那段的长度。
func firstDiffIndex(a, b []byte) int {
	n := min(len(a), len(b))
	for i := range n {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}

// describeLineAt 取出 b 里包含位置 p 的那一行并加引号显示；p 已经到达末尾时标明内容到此结束。
func describeLineAt(b []byte, p int) string {
	start := bytes.LastIndexByte(b[:min(p, len(b))], '\n') + 1
	end := len(b)
	if p < len(b) {
		if i := bytes.IndexByte(b[p:], '\n'); i >= 0 {
			end = p + i
		}
	}
	text := strconv.Quote(truncateRunes(string(b[start:end])))
	if p >= len(b) {
		text += "（内容到此结束）"
	}
	return text
}
