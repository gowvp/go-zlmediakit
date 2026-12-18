package apidiff

import (
	"errors"
	"fmt"
	"strings"
)

// 逐字节的类别：文本扫描时只在「代码」里数括号、找宏，注释和字符串里的内容一律跳过。
const (
	byteCode    byte = iota // 普通代码
	byteComment             // 注释（含 // 与 /* */）
	byteString              // 字符串或字符字面量（含引号）
)

// classifyBytes 逐字节标出源码里哪些是代码、注释、字符串。
// 只需要识别到能正确数花括号和圆括号的程度，不做完整的 C++ 词法分析。
func classifyBytes(src string) []byte {
	kinds := make([]byte, len(src))
	for i := 0; i < len(src); {
		i = markAt(src, kinds, i)
	}
	return kinds
}

// markAt 从位置 i 起识别一个记号，标好它的类别，返回下一个要看的位置。
func markAt(src string, kinds []byte, i int) int {
	c := src[i]
	switch {
	case c == '/' && i+1 < len(src) && src[i+1] == '/':
		return fill(kinds, i, lineEnd(src, i), byteComment)
	case c == '/' && i+1 < len(src) && src[i+1] == '*':
		end := strings.Index(src[i+2:], "*/")
		if end < 0 {
			return fill(kinds, i, len(src), byteComment)
		}
		return fill(kinds, i, i+2+end+2, byteComment)
	case c == '"':
		return fill(kinds, i, stringEnd(src, i), byteString)
	case c == '\'' && !isDigitSeparator(src, i):
		return fill(kinds, i, quoteEnd(src, i, '\''), byteString)
	}
	return i + 1
}

// fill 把 [from, to) 标成类别 kind，返回 to。
func fill(kinds []byte, from, to int, kind byte) int {
	for j := from; j < to; j++ {
		kinds[j] = kind
	}
	return to
}

// lineEnd 返回从 i 起这一行的行尾（换行符的位置，没有换行就是文本末尾）。
func lineEnd(src string, i int) int {
	if n := strings.IndexByte(src[i:], '\n'); n >= 0 {
		return i + n
	}
	return len(src)
}

// isDigitSeparator 判断位置 i 的单引号是不是 C++14 的数字分隔符（如 1'000），它不是字符字面量的开头。
func isDigitSeparator(src string, i int) bool {
	return i > 0 && i+1 < len(src) && isAlnum(src[i-1]) && isAlnum(src[i+1])
}

// isAlnum 判断是不是字母、数字或下划线。
func isAlnum(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// stringEnd 返回以 i 处双引号开头的字符串字面量的结束位置（引号之后）；识别 R"分隔符(...)分隔符" 原始字符串。
func stringEnd(src string, i int) int {
	if i > 0 && src[i-1] == 'R' {
		if end, ok := rawStringEnd(src, i); ok {
			return end
		}
	}
	return quoteEnd(src, i, '"')
}

// rawStringEnd 处理原始字符串：R"delim( ... )delim"；格式不对时返回 false，按普通字符串处理。
func rawStringEnd(src string, i int) (int, bool) {
	open := strings.IndexByte(src[i:], '(')
	if open < 0 || open > 17 {
		return 0, false
	}
	closing := ")" + src[i+1:i+open] + `"`
	end := strings.Index(src[i+open:], closing)
	if end < 0 {
		return len(src), true
	}
	return i + open + end + len(closing), true
}

// quoteEnd 返回以 i 处 quote 开头的普通字面量的结束位置：遇到没有转义的同类引号结束，
// 遇到换行也结束（C++ 字符串不能跨行，残缺的字面量不该吞掉后面的代码）。
func quoteEnd(src string, i int, quote byte) int {
	for j := i + 1; j < len(src); j++ {
		switch src[j] {
		case '\\':
			j++
		case quote:
			return j + 1
		case '\n':
			return j
		}
	}
	return len(src)
}

// matchClose 从位置 open（必须是代码里的 openCh）起，找配对的 closeCh 的位置；括号不平衡就返回错误。
func matchClose(src string, kinds []byte, open int, openCh, closeCh byte) (int, error) {
	depth := 0
	for j := open; j < len(src); j++ {
		if kinds[j] != byteCode {
			continue
		}
		switch src[j] {
		case openCh:
			depth++
		case closeCh:
			depth--
			if depth == 0 {
				return j, nil
			}
		}
	}
	return 0, errors.New("括号没有配对")
}

// lineOf 返回字节位置 pos 所在的行号（从 1 起）。
func lineOf(src string, pos int) int {
	return strings.Count(src[:pos], "\n") + 1
}

// guardFrame 是一层 #if 的状态：conds 是这层各个分支自己写的条件（没有取反），按出现顺序；
// current 是当前分支生效的条件文字（#else 与 #elif 要把前面各分支的条件取反）。
type guardFrame struct {
	conds   []string
	current string
}

// negate 把条件文字取反：复合条件加括号，单个条件直接加或去掉感叹号，避免出现多余括号。
func negate(cond string) string {
	if strings.ContainsAny(cond, " &|") {
		return "!(" + cond + ")"
	}
	if rest, ok := strings.CutPrefix(cond, "!"); ok {
		return rest
	}
	return "!" + cond
}

// guardsByLine 扫描预处理指令，返回每一行（下标是行号减一）生效的条件文字，多层条件用 " && " 连接，无条件的行是空串。
func guardsByLine(src string, kinds []byte) []string {
	lines := strings.Split(src, "\n")
	out := make([]string, len(lines))
	var stack []guardFrame
	offset := 0
	for n, line := range lines {
		stack = applyDirective(stack, src, kinds, offset, line)
		out[n] = joinGuards(stack)
		offset += len(line) + 1
	}
	return out
}

// applyDirective 处理一行：如果它在代码里以 # 开头，就按指令更新条件栈；返回新栈。
func applyDirective(stack []guardFrame, src string, kinds []byte, offset int, line string) []guardFrame {
	trimmed := strings.TrimLeft(line, " \t")
	if !strings.HasPrefix(trimmed, "#") {
		return stack
	}
	hashPos := offset + len(line) - len(trimmed)
	if hashPos >= len(src) || kinds[hashPos] != byteCode {
		return stack
	}
	name, rest := splitDirective(trimmed)
	switch name {
	case "if":
		return append(stack, newFrame(rest))
	case "ifdef":
		return append(stack, newFrame("defined("+rest+")"))
	case "ifndef":
		return append(stack, newFrame("!defined("+rest+")"))
	case "elif", "else", "endif":
		return branchDirective(stack, name, rest)
	}
	return stack
}

// newFrame 开一层新的 #if，第一个分支的条件就是 cond。
func newFrame(cond string) guardFrame {
	return guardFrame{conds: []string{cond}, current: cond}
}

// branchDirective 处理 #elif、#else、#endif：它们作用在栈顶那一层；栈空（指令不配对）时原样返回。
func branchDirective(stack []guardFrame, name, rest string) []guardFrame {
	if len(stack) == 0 {
		return stack
	}
	top := &stack[len(stack)-1]
	switch name {
	case "endif":
		return stack[:len(stack)-1]
	case "else":
		top.current = negateAll(top.conds)
	default:
		top.current = negateAll(top.conds) + " && " + rest
		top.conds = append(top.conds, rest)
	}
	return stack
}

// negateAll 把前面所有分支的条件都取反后用 && 连起来。
func negateAll(conds []string) string {
	parts := make([]string, len(conds))
	for i, c := range conds {
		parts[i] = negate(c)
	}
	return strings.Join(parts, " && ")
}

// splitDirective 把「# if X」拆成指令名和条件文字：去掉 # 与空白，指令名取开头那一串字母
// （#endif//注释 这种紧贴注释的写法也能认出 endif），条件末尾的注释与多余空白去掉。
func splitDirective(line string) (name, rest string) {
	line = strings.TrimLeft(strings.TrimPrefix(line, "#"), " \t")
	n := 0
	for n < len(line) && line[n] >= 'a' && line[n] <= 'z' {
		n++
	}
	name, rest = line[:n], line[n:]
	if before, _, found := strings.Cut(rest, "//"); found {
		rest = before
	}
	if before, _, found := strings.Cut(rest, "/*"); found {
		rest = before
	}
	return name, strings.Join(strings.Fields(rest), " ")
}

// joinGuards 把条件栈里各层当前条件用 " && " 连成一句。
func joinGuards(stack []guardFrame) string {
	parts := make([]string, 0, len(stack))
	for _, f := range stack {
		if c := f.current; c != "" {
			parts = append(parts, c)
		}
	}
	return strings.Join(parts, " && ")
}

// errorAt 给错误加上「第 N 行」前缀，方便在上游源码里定位。
func errorAt(src string, pos int, err error) error {
	return fmt.Errorf("第 %d 行: %w", lineOf(src, pos), err)
}
