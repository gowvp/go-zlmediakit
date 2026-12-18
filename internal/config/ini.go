package config

import (
	"errors"
	"maps"
	"slices"
	"strings"
)

// 本文件实现 config.ini 的解析和导出。
// 官方版的输出有一整套怪癖（注释跟着下一个键走、先按书写顺序再按字母序输出新增键、
// 行尾一律 \r\n、遇到字节 0xFF 会整体按「文件无效」处理……），通用 INI 库做不到字节一致，
// 所以这里自己实现，规则以 testdata/golden/probes/mini_ini.json 里官方版的真实输出为准。

// iniLineBreak 是导出时的行尾，官方版固定用 \r\n，不管输入是 LF 还是 CRLF。
const iniLineBreak = "\r\n"

// iniTrimChars 是解析时从行首行尾、键名、值两端去掉的字符。
const iniTrimChars = " \r\n\t"

// errInvalidByte 表示解析时遇到了官方版处理不了的字节 0xFF：官方版在这里会抛异常，
// 调用方要把整个文件当成无效文件。
var errInvalidByte = errors.New("config: ini 内容含非法字节 0xFF")

// iniDoc 是一份解析后的 ini：键值表、键的书写顺序、各键（或节）前面的注释。
// 键统一写成「章节.键名」，没有章节的键写成「.键名」。
type iniDoc struct {
	values   map[string]string
	order    []string
	comments map[string]string
}

// newINIDoc 返回一份空的 ini。
func newINIDoc() *iniDoc {
	return &iniDoc{values: map[string]string{}, comments: map[string]string{}}
}

// trimINI 去掉 s 两端的空格、回车、换行、制表符。
// 官方版的去空白表只有 255 项，当「最后一个字符」或「去完尾部空白后的第一个字符」是 0xFF 时
// 会越界抛异常，这里返回 errInvalidByte 对应这种情况（0xFF 出现在中间则没有影响）。
func trimINI(s string) (string, error) {
	for s != "" && strings.IndexByte(iniTrimChars, s[len(s)-1]) >= 0 {
		s = s[:len(s)-1]
	}
	if s != "" && s[len(s)-1] == 0xFF {
		return "", errInvalidByte
	}
	for s != "" && strings.IndexByte(iniTrimChars, s[0]) >= 0 {
		s = s[1:]
	}
	if s != "" && s[0] == 0xFF {
		return "", errInvalidByte
	}
	return s, nil
}

// splitLines 按 \n 切行并丢弃所有空行（连续的 \n 当成一个分隔符）。
// 注意只按 \n 切，所以只有 \r 的文件会被当成一整行。
func splitLines(text string) []string {
	var lines []string
	for part := range strings.SplitSeq(text, "\n") {
		if part != "" {
			lines = append(lines, part)
		}
	}
	return lines
}

// addComment 给 key 记下前置注释。同一个键出现多次时只保留第一次的注释（后面的丢弃），
// 和官方版往 map 里「只插入不覆盖」的行为一致。
func (d *iniDoc) addComment(key, comment string) {
	if _, ok := d.comments[key]; !ok {
		d.comments[key] = comment
	}
}

// parseINI 解析 ini 文本。注释行（; 或 # 开头）和空行攒起来，挂到下一个节头或键上；
// 长度至少 3 且以 [ 开头、] 结尾的行是节头；其他行按第一个 = 拆成键和值，没有 = 时值为空串。
func parseINI(text string) (*iniDoc, error) {
	doc := newINIDoc()
	var tag, comment string
	for _, raw := range splitLines(text) {
		line, err := trimINI(raw)
		if err != nil {
			return nil, err
		}
		switch {
		case line == "" || line[0] == ';' || line[0] == '#':
			comment += line + iniLineBreak
		case len(line) >= 3 && line[0] == '[' && line[len(line)-1] == ']':
			if tag, err = trimINI(line[1 : len(line)-1]); err != nil {
				return nil, err
			}
			doc.addComment(tag, comment)
			comment = ""
		default:
			if err := doc.addKeyLine(tag, line, comment); err != nil {
				return nil, err
			}
			comment = ""
		}
	}
	return doc, nil
}

// addKeyLine 处理一行「键=值」：拼出「章节.键名」，登记注释、书写顺序和值。
func (d *iniDoc) addKeyLine(tag, line, comment string) error {
	name, value, hasEq := strings.Cut(line, "=")
	symbol, err := trimINI(tag + "." + name)
	if err != nil {
		return err
	}
	if hasEq {
		if value, err = trimINI(value); err != nil {
			return err
		}
	}
	d.addComment(symbol, comment)
	d.order = append(d.order, symbol)
	d.values[symbol] = value
	return nil
}

// dump 把 ini 导出成文本：先按书写顺序输出，再按字母序输出书写顺序里没有的键，最后补一个空行。
func (d *iniDoc) dump() string {
	rest := maps.Clone(d.values)
	var b strings.Builder
	d.dumpKeys(&b, rest, d.order)
	if len(rest) > 0 {
		d.dumpKeys(&b, rest, slices.Sorted(maps.Keys(rest)))
	}
	b.WriteString(iniLineBreak)
	return b.String()
}

// dumpKeys 按 keys 的顺序输出键值，输出过的键从 rest 里删掉。
// 节头在「章节名与上一个键不同」时输出，所以第二轮（字母序）开始时会把已经出现过的节头再输出一遍，
// 书写顺序里重复出现的键第二次会输出空值，这些都是官方版的真实行为。
func (d *iniDoc) dumpKeys(b *strings.Builder, rest map[string]string, keys []string) {
	var tag string
	for _, key := range keys {
		section, name, hasDot := strings.Cut(key, ".")
		if !hasDot {
			section, name = "", key
		}
		value := rest[key]
		delete(rest, key)
		if section == "" {
			b.WriteString(d.comments["."+name])
			b.WriteString(name + "=" + value + iniLineBreak)
			continue
		}
		if tag != section {
			tag = section
			if c := d.comments[section]; c != "" {
				b.WriteString(c)
			} else {
				b.WriteString(iniLineBreak)
			}
			b.WriteString("[" + section + "]" + iniLineBreak)
		}
		b.WriteString(d.comments[tag+"."+name])
		b.WriteString(name + "=" + value + iniLineBreak)
	}
}

// mergeFrom 把文件解析结果 file 合并进当前配置：文件里的键覆盖当前值，当前没有的键照样加入，
// 注释和书写顺序整体换成文件的。返回新增（当前不存在）的键，按字母序，调用方可以据此打警告。
func (d *iniDoc) mergeFrom(file *iniDoc) (unknown []string) {
	for _, key := range slices.Sorted(maps.Keys(file.values)) {
		if _, ok := d.values[key]; !ok {
			unknown = append(unknown, key)
		}
		d.values[key] = file.values[key]
	}
	d.order = file.order
	d.comments = file.comments
	return unknown
}
