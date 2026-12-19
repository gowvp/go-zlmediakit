package shell

import (
	"errors"
	"fmt"
	"strings"
)

const (
	// errUnknownOptText 是选项解析失败时回给用户的文字：未知选项、有歧义的缩写、有参选项缺值、无参长选项带等号都是这一句。
	errUnknownOptText = "  未识别的选项,输入\"-h\"获取帮助."

	// helpLong 是解析器自带的帮助选项的长名：每个命令都有 -h/--help，不用命令自己声明。
	helpLong = "help"
)

// errUnknownOpt 是选项解析失败时返回的错误，文字是 errUnknownOptText。
var errUnknownOpt = errors.New(errUnknownOptText)

// option 定义一个命令选项的短选项、长选项名、是否有参数和帮助描述。
type option struct {
	short  rune
	long   string
	hasArg bool
	desc   string
}

// formatHelp 生成符合官方版格式的选项帮助文本。
func formatHelp(opts []option) string {
	maxLong := 0
	for _, o := range opts {
		maxLong = max(maxLong, len(o.long))
	}
	var b strings.Builder
	for _, o := range opts {
		argType := "无参"
		if o.hasArg {
			argType = "有参"
		}
		prefix := fmt.Sprintf("  -%c  --%-*s", o.short, maxLong, o.long)
		fmt.Fprintf(&b, "%s  %s  默认:null  选填  %s\n", prefix, argType, o.desc)
	}
	return b.String()
}

// optParser 保存一次解析的中间状态：可用的选项、参数列表、读到第几个参数，以及已经解析出的结果。
type optParser struct {
	opts []option
	argv []string
	pos  int
	res  map[string]string
}

// parseOptions 模拟 GNU getopt_long 的行为解析命令的选项，返回「长选项名 → 值」（无参选项的值是空串）。
// 解析器自带 -h/--help；不是选项的参数（包括单独的 -）被跳过；遇到 -- 就不再解析；
// 同一个选项出现多次只认第一次；任何一处出错都不返回已解析的部分，直接返回错误文字（帮助文本也走这条路）。
func parseOptions(customOpts []option, argv []string) (map[string]string, error) {
	p := &optParser{
		opts: append([]option{{short: 'h', long: helpLong, desc: "打印此信息"}}, customOpts...),
		argv: argv,
		res:  map[string]string{},
	}
	for p.pos < len(p.argv) {
		arg := p.argv[p.pos]
		if arg == "--" {
			break
		}
		if err := p.parseArg(arg); err != nil {
			return nil, err
		}
	}
	return p.res, nil
}

// parseArg 处理当前这个参数并把读取位置移到它（以及它用掉的值）之后：
// 两个横线开头的是长选项，一个横线开头且不止横线本身的是短选项，其余的不是选项，直接跳过。
func (p *optParser) parseArg(arg string) error {
	switch {
	case strings.HasPrefix(arg, "--"):
		return p.parseLong(arg[len("--"):])
	case arg != "-" && strings.HasPrefix(arg, "-"):
		return p.parseShort(arg[len("-"):])
	default:
		p.pos++
		return nil
	}
}

// parseLong 处理长选项：「名字」「名字=值」或「名字 值」三种写法，名字可以缩写成唯一的前缀。
// 无参选项不能带等号（包括 help），这一条先于「是不是帮助」判断，所以 --help=1 是未识别的选项。
func (p *optParser) parseLong(spec string) error {
	name, val, hasEq := strings.Cut(spec, "=")
	match, ok := matchLongOpt(name, p.opts)
	if !ok || (hasEq && !match.hasArg) {
		return errUnknownOpt
	}
	if match.long == helpLong {
		return p.helpError()
	}
	p.pos++
	if !match.hasArg {
		p.remember(match.long, "")
		return nil
	}
	if !hasEq {
		var err error
		if val, err = p.takeNext(); err != nil {
			return err
		}
	}
	p.remember(match.long, val)
	return nil
}

// parseShort 处理一个短选项参数：可以是几个无参短选项连写（-lk），最后一个选项可以带值，
// 值或者紧跟在后面（-sabc），或者是下一个参数（-s abc）。连写里出现 -h 就立刻返回帮助。
func (p *optParser) parseShort(cluster string) error {
	p.pos++
	chars := []rune(cluster)
	for i, r := range chars {
		match, ok := findShortOpt(r, p.opts)
		if !ok {
			return errUnknownOpt
		}
		if match.long == helpLong {
			return p.helpError()
		}
		if !match.hasArg {
			p.remember(match.long, "")
			continue
		}
		return p.rememberShortValue(match.long, string(chars[i+1:]))
	}
	return nil
}

// rememberShortValue 记下有参短选项的值：紧跟在选项后面的内容非空就用它，否则取下一个参数。
func (p *optParser) rememberShortValue(key, inline string) error {
	val := inline
	if val == "" {
		var err error
		if val, err = p.takeNext(); err != nil {
			return err
		}
	}
	p.remember(key, val)
	return nil
}

// takeNext 取下一个参数当作选项的值并把读取位置移到它后面；已经没有下一个参数就是选项缺值。
func (p *optParser) takeNext() (string, error) {
	if p.pos >= len(p.argv) {
		return "", errUnknownOpt
	}
	val := p.argv[p.pos]
	p.pos++
	return val, nil
}

// remember 记下选项的值：同一个选项出现多次只认第一次，和官方版一致。
func (p *optParser) remember(key, val string) {
	if _, exists := p.res[key]; !exists {
		p.res[key] = val
	}
}

// helpError 返回帮助文本：选项里出现 -h 或 --help 时整条命令只显示帮助，不再往下解析。
func (p *optParser) helpError() error {
	return errors.New(formatHelp(p.opts))
}

// matchLongOpt 以前缀匹配长选项名，支持唯一前缀缩写。
func matchLongOpt(prefix string, opts []option) (option, bool) {
	var match option
	count := 0
	for _, o := range opts {
		if o.long == prefix {
			return o, true
		}
		if strings.HasPrefix(o.long, prefix) {
			match = o
			count++
		}
	}
	if count == 1 {
		return match, true
	}
	return option{}, false
}

// findShortOpt 匹配单字符短选项。
func findShortOpt(r rune, opts []option) (option, bool) {
	for _, o := range opts {
		if o.short == r {
			return o, true
		}
	}
	return option{}, false
}
