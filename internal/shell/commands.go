package shell

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// clearScreenSeq 是 clear 命令输出的终端控制序列：清屏并把光标移到左上角。
	clearScreenSeq = "\x1b[2J\x1b[H"

	// unknownCommandFmt 是命令名不存在时回给用户的文字，%s 是用户输入的命令名。
	unknownCommandFmt = `  未识别的命令"%s",输入 "help" 获取帮助.`

	// 下面几项是 media 命令的选项长名，也是解析结果里的键。
	optList   = "list"
	optKick   = "kick"
	optSchema = "schema"
	optVhost  = "vhost"
	optApp    = "app"
	optStream = "stream"
)

// errExit 表示命令要求结束会话（exit、quit），不是真正的错误：既不输出内容，也不再打印提示符。
var errExit = errors.New("shell: exit")

// command 是一个 shell 命令：名字、说明、选项，以及选项解析完成后执行的动作。
// 命令只往 out 里写要显示的内容，写什么都由命令决定；会话负责把它发出去并补上提示符。
type command struct {
	name string
	desc string
	opts []option
	run  func(s *session, args map[string]string, out *strings.Builder) error
}

// builtinCommands 返回全部内置命令，按名字排序：help 的列表就按这个顺序输出，和官方版用有序表存命令一致。
func builtinCommands() []command {
	cmds := []command{
		{name: "clear", desc: "清空屏幕输出", run: runClear},
		{name: "exit", desc: "退出shell", run: runExit},
		{name: "help", desc: "打印帮助信息", run: runHelp},
		{name: "media", desc: "媒体源相关操作.", run: runMedia, opts: []option{
			{short: 'k', long: optKick, desc: "踢出媒体源"},
			{short: 'l', long: optList, desc: "列出媒体源"},
			{short: 'S', long: optSchema, hasArg: true, desc: "协议筛选"},
			{short: 'v', long: optVhost, hasArg: true, desc: "虚拟主机筛选"},
			{short: 'a', long: optApp, hasArg: true, desc: "应用名筛选"},
			{short: 's', long: optStream, hasArg: true, desc: "流id筛选"},
		}},
		{name: "quit", desc: "退出shell", run: runExit},
	}
	slices.SortFunc(cmds, func(a, b command) int { return strings.Compare(a.name, b.name) })
	return cmds
}

// runClear 输出清屏序列。
func runClear(_ *session, _ map[string]string, out *strings.Builder) error {
	out.WriteString(clearScreenSeq)
	return nil
}

// runExit 要求结束会话；exit 和 quit 共用这一个动作。
func runExit(*session, map[string]string, *strings.Builder) error { return errExit }

// runHelp 列出全部命令：每行是「  名字（补空格对齐）  说明」，以换行结尾。
func runHelp(s *session, _ map[string]string, out *strings.Builder) error {
	width := 0
	for _, c := range s.srv.cmds {
		width = max(width, len(c.name))
	}
	for _, c := range s.srv.cmds {
		fmt.Fprintf(out, "  %-*s  %s\n", width, c.name, c.desc)
	}
	return nil
}

// runMedia 按筛选条件遍历媒体源：带 -l 就逐行列出地址（行首一个制表符，以 CRLF 结尾），
// 否则带 -k 就强制关闭它们，什么都不带什么也不做。-l 和 -k 同时出现时只列出不关闭。
// 关闭放到另一个 goroutine 里做，命令本身不等结果，也不输出任何内容。官方版把「踢出成功」写进了
// 会话线程已经发走的输出里，客户端从来收不到，所以这里也不输出。
func runMedia(s *session, args map[string]string, out *strings.Builder) error {
	_, list := args[optList]
	_, kick := args[optKick]
	var kicked []*media.Source
	s.srv.opts.Media.ForEach(func(src *media.Source) {
		switch {
		case list:
			fmt.Fprintf(out, "\t%s\r\n", src.URL())
		case kick:
			kicked = append(kicked, src)
		}
	}, args[optSchema], args[optVhost], args[optApp], args[optStream])
	if len(kicked) > 0 {
		go closeSources(kicked)
	}
	return nil
}

// closeSources 强制关闭一批媒体源。
func closeSources(sources []*media.Source) {
	for _, src := range sources {
		src.Close(true)
	}
}

// isArgSpace 判断字符是不是命令行里分隔参数的空白：空格、制表符、回车、换行。
func isArgSpace(r rune) bool { return r == ' ' || r == '\t' || r == '\r' || r == '\n' }

// execute 执行一行命令：按空白切分，找到命令、解析选项、运行，返回要发给用户的内容；
// keep 为假表示命令要求断开连接（此时不再输出，也不打印提示符）。
// 一行里的 NUL 字节之后的内容被忽略（官方版按 C 字符串处理）；空行和只有空白的行什么也不做。
func (s *session) execute(line string) (out string, keep bool) {
	if i := strings.IndexByte(line, 0); i >= 0 {
		line = line[:i]
	}
	argv := strings.FieldsFunc(line, isArgSpace)
	if len(argv) == 0 {
		return "", true
	}
	cmd := s.srv.lookup(argv[0])
	if cmd == nil {
		return fmt.Sprintf(unknownCommandFmt, argv[0]) + "\r\n", true
	}
	args, err := parseOptions(cmd.opts, argv[1:])
	if err != nil {
		return err.Error() + "\r\n", true
	}
	var b strings.Builder
	if err := cmd.run(s, args, &b); errors.Is(err, errExit) {
		return "", false
	}
	return b.String(), true
}
