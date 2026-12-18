// Package cli 解析 MediaServer 的命令行：选项、默认值、--help 和 -v 的输出、退出码都和官方版一致。
//
// 官方版用 glibc 的 getopt_long 解析参数，这里复现它对外可见的行为：
// 长选项可以缩写成唯一前缀、可以写成 --opt=值 或 --opt 值，短选项可以合并（-dv）、
// 值可以紧跟短选项（-l3），非选项参数被忽略，"--" 之后不再解析。
package cli

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/version"
)

const (
	// exitFailure 是官方版 main 返回 -1 时进程看到的退出码（-1 & 0xFF）；帮助、未识别选项都走这个码。
	exitFailure = 255

	// unknownOptionMsg 是官方版遇到未识别选项（或缺少选项值）时输出的提示。
	unknownOptionMsg = "  未识别的选项,输入\"-h\"获取帮助."

	// 日志选项的默认值，写在 --help 里。
	defaultLevel     = "1"
	defaultMaxDay    = "7"
	defaultAffinity  = "1"
	defaultLogSlice  = "100"
	defaultLogSizeMB = "256"
)

// argKind 是选项后面跟值的方式。
type argKind int

const (
	argNone     argKind = iota // 无参
	argRequired                // 有参
)

// option 是一个命令行选项的定义。
type option struct {
	short  byte   // 简称，0 表示没有
	long   string // 全称
	kind   argKind
	def    string // 默认值，空串表示没有（--help 里显示 null）
	hasDef bool
	desc   string
}

// Options 是解析完成后的启动参数。
type Options struct {
	Daemon    bool   // -d：以守护方式启动
	Level     int    // -l：日志等级，已夹到 0~4
	MaxDay    int    // -m：日志最多保存天数
	Config    string // -c：配置文件路径
	SSL       string // -s：证书文件或文件夹
	Threads   int    // -t：事件协程组数，0 表示按 CPU 数
	Affinity  bool   // --affinity：是否设置 CPU 亲和性
	LogSlice  int    // --log-slice：最多保留的日志文件个数
	LogSizeMB int    // --log-size：单个日志文件最大容量（MB）
	LogDir    string // --log-dir：日志目录
}

// Env 是解析需要的运行环境：默认值里的路径和线程数来自它。
type Env struct {
	ExeDir string // 可执行文件所在目录，必须以路径分隔符结尾
	CPUs   int    // 机器的逻辑 CPU 数，--threads 的默认值
}

// Outcome 表示命令行解析提前结束了进程：要把 Out 写到标准输出，再以 Code 退出。
type Outcome struct {
	Code int
	Out  string
}

// optionTable 按官方版登记顺序返回全部选项（--help 就按这个顺序输出）。
// -d 只有非 Windows 平台才有，和官方版的编译条件一致。
func optionTable(env Env) []option {
	opts := []option{{short: 'h', long: "help", kind: argNone, desc: "打印此信息"}}
	if runtime.GOOS != "windows" {
		opts = append(opts, option{short: 'd', long: "daemon", kind: argNone, desc: "是否以Daemon方式启动"})
	}
	return append(opts,
		option{short: 'l', long: "level", kind: argRequired, def: defaultLevel, hasDef: true, desc: "日志等级,LTrace~LError(0~4)"},
		option{short: 'm', long: "max_day", kind: argRequired, def: defaultMaxDay, hasDef: true, desc: "日志最多保存天数"},
		option{short: 'c', long: "config", kind: argRequired, def: env.ExeDir + "config.ini", hasDef: true, desc: "配置文件路径"},
		option{short: 's', long: "ssl", kind: argRequired, def: env.ExeDir + "default.pem", hasDef: true, desc: "ssl证书文件或文件夹,支持p12/pem类型"},
		option{short: 't', long: "threads", kind: argRequired, def: strconv.Itoa(env.CPUs), hasDef: true, desc: "启动事件触发线程数"},
		option{long: "affinity", kind: argRequired, def: defaultAffinity, hasDef: true, desc: "是否启动cpu亲和性设置"},
		option{short: 'v', long: "version", kind: argNone, desc: "显示版本号"},
		option{long: "log-slice", kind: argRequired, def: defaultLogSlice, hasDef: true, desc: "最大保存日志切片个数"},
		option{long: "log-size", kind: argRequired, def: defaultLogSizeMB, hasDef: true, desc: "单个日志切片最大容量,单位MB"},
		option{long: "log-dir", kind: argRequired, def: env.ExeDir + "log/", hasDef: true, desc: "日志保存文件夹路径"},
	)
}

// helpText 生成 --help 的输出：每个选项一行，长选项名和默认值各自按最长的补空格对齐。
func helpText(opts []option) string {
	maxLong, maxDef := 0, len("null")
	for _, o := range opts {
		maxLong = max(maxLong, len(o.long))
		if o.hasDef {
			maxDef = max(maxDef, len(o.def))
		}
	}
	var b strings.Builder
	for _, o := range opts {
		if o.short != 0 {
			fmt.Fprintf(&b, "  -%c  --%s", o.short, o.long)
		} else {
			fmt.Fprintf(&b, "      --%s", o.long)
		}
		b.WriteString(strings.Repeat(" ", maxLong-len(o.long)))
		kind := "无参"
		if o.kind == argRequired {
			kind = "有参"
		}
		def := "null"
		if o.hasDef {
			def = o.def
		}
		fmt.Fprintf(&b, "  %s  默认:%s%s  选填  %s\n", kind, def, strings.Repeat(" ", maxDef-len(def)), o.desc)
	}
	return b.String()
}

// versionText 生成 -v 的输出。
func versionText() string {
	return "编译日期: " + version.BuildTime + "\n" +
		"代码日期: " + version.CommitTime + "\n" +
		"当前git分支: " + version.Branch + "\n" +
		"当前git hash值: " + version.CommitHash + "\n"
}

// hit 是解析过程中遇到的一个选项和它的值。
type hit struct {
	opt *option
	val string
}

// Parse 解析 args（不含程序名）。返回的 Outcome 不为 nil 表示进程应该直接退出：
// -h 和解析错误输出文字后退出码是 255，-v 输出版本后退出码是 0。
// 选项按出现顺序处理：-v -h 先打印版本就退出，-h -v 先打印帮助就退出，和官方版一致。
// 同一个选项出现多次时，取第一次的值。
func Parse(args []string, env Env) (Options, *Outcome) {
	table := optionTable(env)
	hits, errMsg := scan(args, table)
	vals := map[string]string{}
	for _, h := range hits {
		switch h.opt.long {
		case "help":
			return Options{}, &Outcome{Code: exitFailure, Out: helpText(table) + "\n"}
		case "version":
			return Options{}, &Outcome{Code: 0, Out: versionText()}
		}
		if _, dup := vals[h.opt.long]; !dup {
			vals[h.opt.long] = h.val
		}
	}
	if errMsg != "" {
		return Options{}, &Outcome{Code: exitFailure, Out: errMsg + "\n"}
	}
	return build(vals, table), nil
}

// build 把收集到的选项值（没给的用默认值）转成 Options；数字按 atoi 的习惯解析，读不出来当 0。
func build(vals map[string]string, table []option) Options {
	get := func(long string) string {
		if v, ok := vals[long]; ok {
			return v
		}
		for _, o := range table {
			if o.long == long {
				return o.def
			}
		}
		return ""
	}
	_, daemon := vals["daemon"]
	return Options{
		Daemon:    daemon,
		Level:     min(max(atoi(get("level")), 0), 4),
		MaxDay:    atoi(get("max_day")),
		Config:    get("config"),
		SSL:       get("ssl"),
		Threads:   atoi(get("threads")),
		Affinity:  truthy(get("affinity")),
		LogSlice:  atoi(get("log-slice")),
		LogSizeMB: atoi(get("log-size")),
		LogDir:    get("log-dir"),
	}
}

// atoi 取字符串开头的整数（允许前导空白和正负号），读不出来返回 0，和 C 的 atoi 一致。
func atoi(s string) int {
	s = strings.TrimLeft(s, " \t\n\v\f\r")
	end := 0
	for i, c := range s {
		if (c == '-' || c == '+') && i == 0 || c >= '0' && c <= '9' {
			end = i + 1
			continue
		}
		break
	}
	n, err := strconv.Atoi(strings.TrimPrefix(s[:end], "+"))
	if err != nil {
		return 0
	}
	return n
}

// truthy 判断开关型取值：官方版的 variant 转 bool 时，空串、"0"、"false" 为假，其余为真。
func truthy(s string) bool {
	return s != "" && s != "0" && !strings.EqualFold(s, "false")
}

// scan 按 getopt_long 的规则从头扫描 args，返回已识别的选项；遇到错误时返回错误提示，
// 错误之前已经识别的选项仍然返回（它们的回调在出错之前就已经执行了）。
func scan(args []string, table []option) (hits []hit, errMsg string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return hits, ""
		case strings.HasPrefix(a, "--"):
			h, used, msg := scanLong(args, i, table)
			if msg != "" {
				return hits, msg
			}
			hits, i = append(hits, h), i+used
		case len(a) > 1 && a[0] == '-':
			var cluster []hit
			var used int
			cluster, used, errMsg = scanShort(args, i, table)
			hits, i = append(hits, cluster...), i+used
			if errMsg != "" {
				return hits, errMsg
			}
		}
	}
	return hits, ""
}

// scanLong 解析 args[i] 这个长选项，used 是它额外吃掉的后续参数个数（0 或 1）。
func scanLong(args []string, i int, table []option) (h hit, used int, errMsg string) {
	name, val, hasVal := strings.Cut(args[i][2:], "=")
	o := matchLong(name, table)
	if o == nil {
		return hit{}, 0, unknownOptionMsg
	}
	switch {
	case o.kind == argNone && hasVal:
		return hit{}, 0, unknownOptionMsg
	case o.kind == argRequired && !hasVal:
		if i+1 >= len(args) {
			return hit{}, 0, unknownOptionMsg
		}
		return hit{opt: o, val: args[i+1]}, 1, ""
	}
	return hit{opt: o, val: val}, 0, ""
}

// matchLong 按名字找长选项：先找完全相同的，没有就找唯一的前缀匹配；有多个候选返回 nil（getopt_long 报歧义）。
func matchLong(name string, table []option) *option {
	var found *option
	for i := range table {
		o := &table[i]
		if o.long == name {
			return o
		}
		if name != "" && strings.HasPrefix(o.long, name) {
			if found != nil {
				return nil
			}
			found = o
		}
	}
	return found
}

// scanShort 解析 args[i] 这个短选项串（可能合并了多个，如 -dv，也可能带值，如 -l3）。
func scanShort(args []string, i int, table []option) (hits []hit, used int, errMsg string) {
	cluster := args[i][1:]
	for j := 0; j < len(cluster); j++ {
		o := matchShort(cluster[j], table)
		if o == nil {
			return hits, used, unknownOptionMsg
		}
		if o.kind == argNone {
			hits = append(hits, hit{opt: o})
			continue
		}
		if rest := cluster[j+1:]; rest != "" {
			return append(hits, hit{opt: o, val: rest}), used, ""
		}
		if i+1 >= len(args) {
			return hits, used, unknownOptionMsg
		}
		return append(hits, hit{opt: o, val: args[i+1]}), 1, ""
	}
	return hits, used, ""
}

// matchShort 按简称找选项，找不到返回 nil。
func matchShort(c byte, table []option) *option {
	for i := range table {
		if table[i].short == c {
			return &table[i]
		}
	}
	return nil
}
