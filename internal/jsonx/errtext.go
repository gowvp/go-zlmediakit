package jsonx

import (
	"bytes"
	"fmt"
	"regexp"
)

// 这个文件给出「官方版解析 JSON 失败时的报错文字」。官方版用 jsoncpp 的 operator>>（CharReader 默认设置）解析
// Hook 的应答，失败时把 jsoncpp 的报错原文拼到「[parse json failed]:」后面回给客户端，所以文字要逐字一致。
// 下面按 jsoncpp 读取器的顺序检查文档，找出它会报的第一个错；官方版金样 testdata/golden/probes/jsoncpp_reader.json
// 的 stream.exception 逐条核对过（见 errtext_test.go）。这里只找错，不产生值，值仍由 Parse 解析。

const (
	// stackLimit 是官方版读值时允许的最大嵌套层数（含根），超过时 jsoncpp 直接抛异常。
	stackLimit = 1000
	// stackLimitText 是嵌套超限异常的文字：不带行列号，也没有结尾换行。
	stackLimitText = "Exceeded stackLimit in readValue()."
	// utf8BOM 是文档开头可以带的 UTF-8 字节序标记，官方版默认跳过它，行列号从它后面开始数。
	utf8BOM = "\xEF\xBB\xBF"

	msgValueExpected  = "Syntax error: value, object or array expected."
	msgMemberName     = "Missing '}' or object member name"
	msgMissingColon   = "Missing ':' after object member name"
	msgMissingObjEnd  = "Missing ',' or '}' in object declaration"
	msgMissingArrEnd  = "Missing ',' or ']' in array declaration"
	msgEmptyEscape    = "Empty escape sequence in string"
	msgBadEscape      = "Bad escape sequence in string"
	msgUnicodeDigits  = "Bad unicode escape sequence in string: four digits expected."
	msgUnicodeHex     = "Bad unicode escape sequence in string: hexadecimal digit expected."
	msgSurrogateShort = "additional six characters expected to parse unicode surrogate pair."
	msgSurrogateNext  = "expecting another \\u token to begin the second half of a unicode surrogate pair"

	// noExtra 表示这条错误没有附加位置（不输出「See Line … for detail.」）。
	noExtra = -1
)

// realNumberRE 是 jsoncpp 把数字当浮点数读时能接受的写法（C++ 流读 double 的规则）：
// 可选正负号，整数部分或小数部分至少有一个数字，指数部分如果有，后面必须跟数字。
var realNumberRE = regexp.MustCompile(`^[+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

// tokenKind 是读取器切出来的记号种类，只保留判断对错需要的区分。
type tokenKind int

const (
	tokEnd             tokenKind = iota // 文档结束，或遇到 NUL 字节
	tokObjectBegin                      // {
	tokObjectEnd                        // }
	tokArrayBegin                       // [
	tokArrayEnd                         // ]
	tokString                           // 完整的字符串（含两侧引号）
	tokNumber                           // 数字
	tokLiteral                          // true、false、null
	tokArraySeparator                   // ,
	tokMemberSeparator                  // :
	tokComment                          // 注释
	tokError                            // 认不出的字符，或没写完的字符串、字面量、注释
)

// punctuation 是单个字符就构成记号的标点。
var punctuation = map[byte]tokenKind{
	'{': tokObjectBegin, '}': tokObjectEnd, '[': tokArrayBegin, ']': tokArrayEnd,
	',': tokArraySeparator, ':': tokMemberSeparator,
}

// token 是一个记号：种类，以及在文档里的起止位置（左闭右开）。
type token struct {
	kind       tokenKind
	start, end int
}

// errReader 按 jsoncpp 读取器的顺序扫描文档，记下遇到的第一个错误。
// 官方版出错后只会回到上层做恢复，不会再追加新的错误，所以只需要记第一个。
type errReader struct {
	doc    []byte
	pos    int    // 下一个要读的位置
	depth  int    // 当前读的这个值外面已经套了几层（含根），对应官方的节点栈大小
	msg    string // 第一个错误的文字，没有错误时为空
	at     int    // 第一个错误所在记号的起点
	extra  int    // 第一个错误的附加位置，没有时为 noExtra
	thrown bool   // 嵌套层数超限，官方版此时抛异常而不是记错误
}

// ErrorText 返回官方版解析 data 失败时的报错原文，failed 为 false 表示官方版能解析它。
// 报错原文有两种：嵌套超限时是固定的一行异常文字；其余是「* Line 行, Column 列」加原因的多行文字，每行以换行结尾。
// 官方版只看第一个完整的值，值后面的多余内容不报错，所以这里也不检查。
func ErrorText(data []byte) (text string, failed bool) {
	r := &errReader{doc: bytes.TrimPrefix(data, []byte(utf8BOM)), depth: 1, extra: noExtra}
	ok := r.readValue()
	switch {
	case r.thrown:
		return stackLimitText, true
	case !ok:
		return r.format(), true
	}
	return "", false
}

// format 按官方版 getFormattedErrorMessages 的格式写出第一个错误：位置一行，原因一行，有附加位置再加一行。
func (r *errReader) format() string {
	text := "* " + r.location(r.at) + "\n  " + r.msg + "\n"
	if r.extra != noExtra {
		text += "See " + r.location(r.extra) + " for detail.\n"
	}
	return text
}

// location 把文档里的位置换成「Line 行, Column 列」（都从 1 开始数）。
// \r\n、单独的 \r、单独的 \n 都算一次换行，和官方版一致。
func (r *errReader) location(pos int) string {
	line, lineStart := 0, 0
	for cur := 0; cur < pos && cur < len(r.doc); {
		c := r.doc[cur]
		cur++
		if c == '\r' && cur < len(r.doc) && r.doc[cur] == '\n' {
			cur++
		}
		if c == '\r' || c == '\n' {
			lineStart = cur
			line++
		}
	}
	return fmt.Sprintf("Line %d, Column %d", line+1, pos-lineStart+1)
}

// addError 记下第一个错误并返回 false，方便调用处直接 return。
func (r *errReader) addError(msg string, at, extra int) bool {
	if r.msg == "" {
		r.msg, r.at, r.extra = msg, at, extra
	}
	return false
}

// readValue 读一个值：先查嵌套层数，再按第一个记号决定读对象、数组、数字、字符串还是字面量。
func (r *errReader) readValue() bool {
	if r.depth > stackLimit {
		r.thrown = true
		return false
	}
	tok := r.readTokenSkippingComments()
	switch tok.kind {
	case tokObjectBegin:
		return r.readObject()
	case tokArrayBegin:
		return r.readArray()
	case tokNumber:
		return r.checkNumber(tok)
	case tokString:
		return r.checkString(tok)
	case tokLiteral:
		return true
	}
	return r.addError(msgValueExpected, tok.start, noExtra)
}

// readChild 读对象成员或数组元素的值：它外面多套了一层，嵌套计数要加一。
func (r *errReader) readChild() bool {
	r.depth++
	defer func() { r.depth-- }()
	return r.readValue()
}

// readObject 读一个对象（左花括号已经读过）。成员名必须是字符串；注释只能出现在记号之间，
// 但冒号前面不能有注释；右花括号前允许多一个逗号。
func (r *errReader) readObject() bool {
	var tok token
	for {
		tok = r.readTokenSkippingComments()
		if tok.kind == tokObjectEnd {
			return true
		}
		if tok.kind != tokString {
			break
		}
		if !r.checkString(tok) {
			return false
		}
		if colon := r.readToken(); colon.kind != tokMemberSeparator {
			return r.addError(msgMissingColon, colon.start, noExtra)
		}
		if !r.readChild() {
			return false
		}
		sep := r.readTokenSkippingComments()
		if sep.kind == tokObjectEnd {
			return true
		}
		if sep.kind != tokArraySeparator {
			return r.addError(msgMissingObjEnd, sep.start, noExtra)
		}
	}
	return r.addError(msgMemberName, tok.start, noExtra)
}

// readArray 读一个数组（左方括号已经读过）。右方括号前允许多一个逗号，
// 但右方括号只有紧跟在空白后面才被认出来，前面隔着注释时按「缺少值」报错。
func (r *errReader) readArray() bool {
	for {
		r.skipSpaces()
		if r.pos < len(r.doc) && r.doc[r.pos] == ']' {
			r.readToken()
			return true
		}
		if !r.readChild() {
			return false
		}
		sep := r.readTokenSkippingComments()
		if sep.kind == tokArrayEnd {
			return true
		}
		if sep.kind != tokArraySeparator {
			return r.addError(msgMissingArrEnd, sep.start, noExtra)
		}
	}
}

// readTokenSkippingComments 读下一个记号，注释记号直接跳过。
func (r *errReader) readTokenSkippingComments() token {
	tok := r.readToken()
	for tok.kind == tokComment {
		tok = r.readToken()
	}
	return tok
}

// readToken 跳过空白后读一个记号；认不出或没写完的都归为 tokError。
func (r *errReader) readToken() token {
	r.skipSpaces()
	tok := token{start: r.pos}
	ok := true
	switch c := r.nextChar(); {
	case c == '"':
		tok.kind, ok = tokString, r.readString()
	case c == '/':
		tok.kind, ok = tokComment, r.readComment()
	case c >= '0' && c <= '9':
		tok.kind = tokNumber
		r.readNumber(false)
	case c == '-' || c == '+':
		tok.kind, ok = tokNumber, r.readNumber(true)
	case c == 't':
		tok.kind, ok = tokLiteral, r.match("rue")
	case c == 'f':
		tok.kind, ok = tokLiteral, r.match("alse")
	case c == 'n':
		tok.kind, ok = tokLiteral, r.match("ull")
	case c == 0:
		tok.kind = tokEnd
	default:
		tok.kind, ok = punctuation[c]
	}
	if !ok {
		tok.kind = tokError
	}
	tok.end = r.pos
	return tok
}

// nextChar 取下一个字节并前进；到文档末尾时返回 0 且不前进。
func (r *errReader) nextChar() byte {
	if r.pos >= len(r.doc) {
		return 0
	}
	c := r.doc[r.pos]
	r.pos++
	return c
}

// skipSpaces 跳过空格、制表符、回车和换行。
func (r *errReader) skipSpaces() {
	for r.pos < len(r.doc) {
		if c := r.doc[r.pos]; c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			return
		}
		r.pos++
	}
}

// match 要求接下来的字节正好是 word 并跳过它；不匹配时不前进。
func (r *errReader) match(word string) bool {
	if !bytes.HasPrefix(r.doc[r.pos:], []byte(word)) {
		return false
	}
	r.pos += len(word)
	return true
}

// readString 读到字符串结束的引号；反斜杠后面的字节原样跳过。没有结束引号返回 false。
func (r *errReader) readString() bool {
	var c byte
	for r.pos < len(r.doc) {
		c = r.nextChar()
		if c == '\\' {
			r.nextChar()
		} else if c == '"' {
			break
		}
	}
	return c == '"'
}

// readComment 读注释的剩余部分（开头的斜杠已读）：块注释必须有结束符，行注释读到行尾，其他写法不是注释。
func (r *errReader) readComment() bool {
	switch r.nextChar() {
	case '*':
		for r.pos+1 < len(r.doc) {
			if c := r.nextChar(); c == '*' && r.doc[r.pos] == '/' {
				break
			}
		}
		return r.nextChar() == '/'
	case '/':
		for r.pos < len(r.doc) {
			c := r.nextChar()
			if c == '\r' && r.pos < len(r.doc) && r.doc[r.pos] == '\n' {
				r.nextChar()
			}
			if c == '\n' || c == '\r' {
				break
			}
		}
		return true
	}
	return false
}

// readNumber 读数字的剩余部分（第一个字符已读）：整数部分、小数部分、指数部分，每部分的数字可以为空，
// 不检查合法性，合法性由 checkNumber 判断。checkInf 为真时第一个字符是正负号，后面紧跟大写 I 当作
// Infinity 的写法，官方版默认不接受它，返回 false。
func (r *errReader) readNumber(checkInf bool) bool {
	if checkInf && r.pos < len(r.doc) && r.doc[r.pos] == 'I' {
		r.pos++
		return false
	}
	isDigit := func(c byte) bool { return c >= '0' && c <= '9' }
	// peek 看下一个字符但不消耗：记号结束位置要停在第一个不属于数字的字符上。
	peek := func() byte {
		if r.pos < len(r.doc) {
			return r.doc[r.pos]
		}
		return 0
	}
	digits := func() {
		for isDigit(peek()) {
			r.pos++
		}
	}
	digits()
	if peek() == '.' {
		r.pos++
		digits()
	}
	if c := peek(); c == 'e' || c == 'E' {
		r.pos++
		if c := peek(); c == '+' || c == '-' {
			r.pos++
		}
		digits()
	}
	return true
}

// checkNumber 判断数字记号能不能被官方版解析：只有数字（可带一个负号）的一定能；
// 否则按浮点数的写法判断，不合法时报「'记号' is not a number.」。
func (r *errReader) checkNumber(tok token) bool {
	text := r.doc[tok.start:tok.end]
	if allDigits(bytes.TrimPrefix(text, []byte("-"))) || realNumberRE.Match(text) {
		return true
	}
	return r.addError("'"+string(text)+"' is not a number.", tok.start, noExtra)
}

// allDigits 判断是否全是数字，空串也算（官方版把单独的负号当作 0）。
func allDigits(b []byte) bool {
	for _, c := range b {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// checkString 检查字符串里的转义：只认 \" \/ \\ \b \f \n \r \t 和 \uXXXX，代理项必须成对。
// 出错时附加位置指向出错字符的后面，输出成「See Line … for detail.」。
func (r *errReader) checkString(tok token) bool {
	cur, end := tok.start+1, tok.end-1
	for cur < end {
		c := r.doc[cur]
		cur++
		if c != '\\' {
			continue
		}
		if cur >= end {
			return r.addError(msgEmptyEscape, tok.start, cur)
		}
		esc := r.doc[cur]
		cur++
		switch esc {
		case '"', '/', '\\', 'b', 'f', 'n', 'r', 't':
		case 'u':
			var ok bool
			if cur, ok = r.checkUnicode(tok, cur, end); !ok {
				return false
			}
		default:
			return r.addError(msgBadEscape, tok.start, cur)
		}
	}
	return true
}

// checkUnicode 检查 \u 后面的内容（cur 指向 u 的下一个字符）：先是四位十六进制；
// 如果是高位代理项，后面还要紧跟 \u 加四位十六进制。返回检查完后的位置。
func (r *errReader) checkUnicode(tok token, cur, end int) (int, bool) {
	code, cur, ok := r.hex4(tok, cur, end)
	if !ok {
		return cur, false
	}
	if code < 0xD800 || code > 0xDBFF {
		return cur, true
	}
	if end-cur < 6 {
		return cur, r.addError(msgSurrogateShort, tok.start, cur)
	}
	first := r.doc[cur]
	cur++
	if first == '\\' {
		second := r.doc[cur]
		cur++
		if second == 'u' {
			_, cur, ok = r.hex4(tok, cur, end)
			return cur, ok
		}
	}
	return cur, r.addError(msgSurrogateNext, tok.start, cur)
}

// hex4 读四位十六进制数。位数不够或遇到非十六进制字符时报错，附加位置分别是当前位置和出错字符的后面。
func (r *errReader) hex4(tok token, cur, end int) (code int, next int, ok bool) {
	if end-cur < 4 {
		return 0, cur, r.addError(msgUnicodeDigits, tok.start, cur)
	}
	for range 4 {
		c := r.doc[cur]
		cur++
		d := hexValue(c)
		if d < 0 {
			return 0, cur, r.addError(msgUnicodeHex, tok.start, cur)
		}
		code = code*16 + d
	}
	return code, cur, true
}

// hexValue 返回十六进制字符对应的数值，不是十六进制字符返回 -1。
func hexValue(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}
