package jsonx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// maxNesting 是允许的最大嵌套层数。官方版 stackLimit 为 1000，嵌套 1000 层即报错，所以最多 999 层。
const maxNesting = 999

// errTooDeep 表示嵌套层数超过 maxNesting。
var errTooDeep = errors.New("jsonx: 解析失败: 嵌套层数超过上限")

// Parse 解析请求体或 Hook 响应体里的 JSON 文本，返回 nil、bool、json.Number、string、[]any 或 map[string]any。
//
// 官方版用 jsoncpp 解析，比标准 JSON 宽松，下面几处真实客户端可能碰到，所以做了兼容：
//  1. 允许 // 行注释和 /* */ 块注释；
//  2. 字符串里允许出现未转义的控制字符（制表符、换行等）；
//  3. 根值后面的多余内容直接忽略（官方版只解析第一个完整的值）；
//  4. 嵌套深度达到 maxNesting+1 层就报错，和官方版的 stackLimit 一致。
//
// 数字用 json.Number 保存，避免长整数被截成 float64。其余宽松写法（前导零、"1."、尾逗号等）
// 只有手写出来的畸形文本才会碰到，不兼容，已登记在 docs/deviations.md。
func Parse(data []byte) (any, error) {
	norm, depth := normalize(data)
	if depth > maxNesting {
		return nil, errTooDeep
	}
	dec := json.NewDecoder(bytes.NewReader(norm))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("jsonx: 解析失败: %w", err)
	}
	return v, nil
}

// normalize 去掉字符串之外的注释，并把字符串里的裸控制字符转成 \u00XX，
// 让官方版接受的这两种写法也能交给标准库解析。根容器闭合后丢弃后面的全部内容，
// 块注释没有结束时同样丢弃后面的内容，这和官方版「只解析第一个完整的值」一致。
// 同时返回遇到的最大嵌套层数。
func normalize(data []byte) ([]byte, int) {
	out := make([]byte, 0, len(data))
	inString := false
	depth, maxDepth := 0, 0
	for i := 0; i < len(data); i++ {
		c := data[i]
		switch {
		case inString:
			out, i, inString = appendStringByte(out, data, i)
		case c == '"':
			inString = true
			out = append(out, c)
		case c == '/' && i+1 < len(data) && data[i+1] == '/':
			i = skipLineComment(data, i)
		case c == '/' && i+1 < len(data) && data[i+1] == '*':
			end := bytes.Index(data[i+2:], []byte("*/"))
			if end < 0 {
				return out, maxDepth
			}
			i += end + 3
			out = append(out, ' ')
		default:
			out = append(out, c)
			if c == '[' || c == '{' {
				depth++
				maxDepth = max(maxDepth, depth)
			} else if (c == ']' || c == '}') && depth > 0 {
				if depth--; depth == 0 {
					return out, maxDepth
				}
			}
		}
	}
	return out, maxDepth
}

// skipLineComment 返回行注释的最后一个字节的位置（换行符本身保留给后面的流程处理）。
func skipLineComment(data []byte, i int) int {
	for i+1 < len(data) && data[i+1] != '\n' {
		i++
	}
	return i
}

// appendStringByte 处理字符串内部的一个字节，返回新的输出、下一个读取位置和是否仍在字符串里。
// 反斜杠连同后面一个字节原样复制；裸控制字符转成 \u00XX。
func appendStringByte(out, data []byte, i int) ([]byte, int, bool) {
	c := data[i]
	switch {
	case c == '\\' && i+1 < len(data):
		return append(out, c, data[i+1]), i + 1, true
	case c == '"':
		return append(out, c), i, false
	case c < 0x20:
		out = append(out, `\u00`...)
		return append(out, hexDigits[c>>4], hexDigits[c&0xf]), i, true
	}
	return append(out, c), i, true
}
