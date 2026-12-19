// Package ffmpeg 负责拉起 FFmpeg 子进程，并按官方版的规则把命令行字符串切成参数。
package ffmpeg

import (
	"fmt"
	"strings"
)

// ParseResult 是一次命令行切分的结果：成功时 Args 是参数列表；
// 失败时 ErrorMsg 说明原因，ErrorPos 是出错时读到的位置（字节下标）。
type ParseResult struct {
	OK       bool
	ErrorMsg string
	ErrorPos int
	Args     []string
}

// ParseError 表示命令行切分失败；Error() 的文字就是官方版写进子进程日志的那一句。
type ParseError struct {
	Msg string
	Pos int
}

// Error 返回官方版日志里的失败说明，格式是 "parse cmd line failed: <原因>, pos: <位置>"，末尾没有换行。
func (e *ParseError) Error() string {
	return fmt.Sprintf("parse cmd line failed: %s, pos: %d", e.Msg, e.Pos)
}

// 切分失败时的提示文字，原样沿用官方版（这些文字会写进子进程日志）。
const (
	errLoneBackslash   = "结尾处孤立的反斜杠（未转义任何字符）"
	errQuoteBackslash  = "双引号内以反斜杠结尾，缺少被转义字符"
	errOpenSingleQuote = "缺少配对的单引号（'）"
	errOpenDoubleQuote = "缺少配对的双引号（\"）"
)

// 单字符转义表：simpleEscapeFrom 里第 i 个字符前面加反斜杠，得到 simpleEscapeTo 里第 i 个字节。
const (
	simpleEscapeFrom = `ntrabfv\"'`
	simpleEscapeTo   = "\n\t\r\a\b\f\v\\\"'"
)

// 八进制和十六进制转义最多读几位数字。
const (
	maxOctalDigits = 3
	maxHexDigits   = 2
)

// quoteState 是切分过程所处的引号状态。
type quoteState int

const (
	stateNormal quoteState = iota // 引号外：空白切分参数，反斜杠转义
	stateSingle                   // 单引号内：一切原样
	stateDouble                   // 双引号内：只有反斜杠转义有特殊含义
)

// shellParser 保存一次切分的进度：输入、读到哪、引号状态、正在拼的参数和已完成的参数。
type shellParser struct {
	in    string
	pos   int
	state quoteState
	cur   []byte
	args  []string
}

// ParseShellLike 把整条命令行切成 execv 用的参数列表，规则和官方版 parse_shell_like 一致：
// 空格、制表、换行切分参数；支持单双引号和反斜杠转义；反斜杠加换行是续行，在任何状态下都被吃掉；
// 不做变量展开、通配符展开和命令替换。官方版的一些怪癖也照旧，比如 \x 后面没有十六进制数字时
// 只吃掉 x、输入结尾处的 \x 会多出一个 0 字节，具体取值见 testdata/golden/probes/process_shellparse.json。
func ParseShellLike(input string) ParseResult {
	p := &shellParser{in: input}
	for p.pos < len(p.in) {
		if p.skipLineContinuation() {
			continue
		}
		if msg := p.step(); msg != "" {
			return ParseResult{ErrorMsg: msg, ErrorPos: p.pos}
		}
	}
	switch p.state {
	case stateSingle:
		return ParseResult{ErrorMsg: errOpenSingleQuote, ErrorPos: p.pos}
	case stateDouble:
		return ParseResult{ErrorMsg: errOpenDoubleQuote, ErrorPos: p.pos}
	}
	p.flush()
	return ParseResult{OK: true, Args: p.args}
}

// skipLineContinuation 吃掉一个「反斜杠加换行」的续行，吃到了返回 true。
func (p *shellParser) skipLineContinuation() bool {
	if p.pos+1 < len(p.in) && p.in[p.pos] == '\\' && p.in[p.pos+1] == '\n' {
		p.pos += 2
		return true
	}
	return false
}

// step 按当前引号状态处理一个字符；返回非空串表示切分失败，内容是失败原因。
func (p *shellParser) step() string {
	c := p.in[p.pos]
	switch p.state {
	case stateSingle:
		p.stepSingle(c)
		return ""
	case stateDouble:
		return p.stepDouble(c)
	default:
		return p.stepNormal(c)
	}
}

// stepNormal 处理引号外的一个字符：空白结束当前参数，引号切换状态，反斜杠转义，其余原样收下。
func (p *shellParser) stepNormal(c byte) string {
	switch {
	case isShellSpace(c):
		p.flush()
		p.pos++
	case c == '\'':
		p.state = stateSingle
		p.pos++
	case c == '"':
		p.state = stateDouble
		p.pos++
	case c == '\\':
		p.pos++
		if p.pos >= len(p.in) {
			return errLoneBackslash
		}
		p.escape()
	default:
		p.take(c)
	}
	return ""
}

// stepSingle 处理单引号内的一个字符：遇到收尾的单引号回到引号外，其余（包括反斜杠）原样收下。
func (p *shellParser) stepSingle(c byte) {
	if c == '\'' {
		p.state = stateNormal
		p.pos++
		return
	}
	p.take(c)
}

// stepDouble 处理双引号内的一个字符：遇到收尾的双引号回到引号外，反斜杠转义，其余原样收下。
func (p *shellParser) stepDouble(c byte) string {
	switch c {
	case '"':
		p.state = stateNormal
		p.pos++
	case '\\':
		p.pos++
		if p.pos >= len(p.in) {
			return errQuoteBackslash
		}
		p.escape()
	default:
		p.take(c)
	}
	return ""
}

// take 把当前字符收进正在拼的参数并前进一位。参数按字节拼，不会把多字节字符拆坏也不会改写非法字节。
func (p *shellParser) take(c byte) {
	p.cur = append(p.cur, c)
	p.pos++
}

// flush 结束正在拼的参数：非空才算一个参数，所以一对空引号不产生参数。
func (p *shellParser) flush() {
	if len(p.cur) == 0 {
		return
	}
	p.args = append(p.args, string(p.cur))
	p.cur = p.cur[:0]
}

// escape 处理反斜杠后面的内容（反斜杠本身已经吃掉，p.pos 指向它后面的字符）。
// 认识的转义换成对应字节；不认识的，官方版直接读下一个字符当普通字符，
// 前面的 \x 没带数字时 x 已被吃掉，位置可能已经到了输入结尾，这时读到的是 0 字节，位置再加一。
func (p *shellParser) escape() {
	if b, ok := p.cEscape(); ok {
		p.cur = append(p.cur, b)
		return
	}
	var next byte
	if p.pos < len(p.in) {
		next = p.in[p.pos]
	}
	p.cur = append(p.cur, next)
	p.pos++
}

// cEscape 识别 \n、\t、八进制（\0 开头）、十六进制（\xHH）等转义，认出来就前进并返回对应字节；认不出返回 false。
func (p *shellParser) cEscape() (byte, bool) {
	c := p.in[p.pos]
	if i := strings.IndexByte(simpleEscapeFrom, c); i >= 0 {
		p.pos++
		return simpleEscapeTo[i], true
	}
	switch c {
	case '0':
		return byte(p.digits(8, maxOctalDigits)), true
	case 'x':
		p.pos++
		if p.pos >= len(p.in) || digitValue(p.in[p.pos]) >= 16 {
			return 0, false
		}
		return byte(p.digits(16, maxHexDigits)), true
	}
	return 0, false
}

// digits 从当前位置起最多读 limit 位 base 进制的数字，返回它们拼成的数值；调用方转成 byte 时只留低 8 位。
func (p *shellParser) digits(base, limit int) int {
	val := 0
	for n := 0; n < limit && p.pos < len(p.in); n++ {
		d := digitValue(p.in[p.pos])
		if d >= base {
			break
		}
		val = val*base + d
		p.pos++
	}
	return val
}

// digitValue 返回一个 ASCII 数字或字母代表的数值（0-9、a-f、A-F），不是十六进制数字返回 16，调用方据此判断进制是否合法。
func digitValue(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return 16
}

// isShellSpace 判断是不是用来切分参数的空白：空格、制表、换行（不含 \r，和官方版一致）。
func isShellSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n'
}
