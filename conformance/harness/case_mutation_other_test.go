package harness

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// hookEdit 返回一个修改基线 Hook 请求的变异函数。
func hookEdit(fn func(h *Request)) func(*model) {
	return func(m *model) { fn(m.hook) }
}

// hookBodyEdit 返回一个把 Hook 请求体换成另一段文本的变异函数。
func hookBodyEdit(from, to string) func(*model) {
	return hookEdit(func(h *Request) { h.Body = []byte(strings.Replace(string(h.Body), from, to, 1)) })
}

// hookBodyLen 是基线 Hook 请求体的字节数，也是它的 Content-Length。
var hookBodyLen = len(hookBodyText)

// spacedHookBody 是在冒号后面加了空格的 Hook 请求体：内容相同，排版不同。
var spacedHookBody = strings.ReplaceAll(hookBodyText, `":`, `": `)

// hookMutations 是第 4 条观测（Hook 请求）上的变异。
var hookMutations = []mutation{
	{
		name: "hook/方法不同", mutate: hookEdit(func(h *Request) { h.Method = "PUT" }),
		diff: lit(report(title4, `请求行: 期望 "POST /index/hook/on_publish HTTP/1.1", 实际 "PUT /index/hook/on_publish HTTP/1.1"`)),
	},
	{
		name: "hook/目标多了查询串", mutate: hookEdit(func(h *Request) { h.Target += "?x=1" }),
		diff: lit(report(title4, `请求行: 期望 "POST /index/hook/on_publish HTTP/1.1", 实际 "POST /index/hook/on_publish?x=1 HTTP/1.1"`)),
	},
	{
		name: "hook/版本不同", mutate: hookEdit(func(h *Request) { h.Version = "HTTP/1.0" }),
		diff: lit(report(title4, `请求行: 期望 "POST /index/hook/on_publish HTTP/1.1", 实际 "POST /index/hook/on_publish HTTP/1.0"`)),
	},
	{
		name: "hook/少一个请求头", mutate: hookEdit(func(h *Request) { h.Headers = dropHeader(h.Headers, "Accept") }),
		diff: lit(report(title4, "请求头 缺少: Accept: */*")),
	},
	{
		name: "hook/多一个请求头", mutate: hookEdit(func(h *Request) { h.Headers = append(h.Headers, Header{"X-Id", "1"}) }),
		diff: lit(report(title4, "请求头 多出: X-Id: 1")),
	},
	{
		name: "hook/请求头值不同", mutate: hookEdit(func(h *Request) { setHeader(h.Headers, "Content-Type", "text/plain") }),
		diff: lit(report(title4, `请求头 Content-Type: 期望 "application/json", 实际 "text/plain"`)),
	},
	{
		name: "hook/请求头顺序不同", mutate: hookEdit(func(h *Request) { h.Headers[0], h.Headers[1] = h.Headers[1], h.Headers[0] }),
		diff: lit(report(title4, "请求头 顺序不同: 期望 [Host Accept Content-Type Content-Length], 实际 [Host Content-Type Accept Content-Length]")),
	},
	{
		name: "hook/请求体同长度值不同", mutate: hookBodyEdit(`"stream":"t"`, `"stream":"u"`),
		diff: lit(report(title4, `请求体 stream: 期望 "t", 实际 "u"`)),
	},
	{
		name: "hook/请求体只有排版不同", mutate: hookBodyEdit(hookBodyText, spacedHookBody),
		diff: lit(report(title4, fmt.Sprintf(`请求头 Content-Length: 期望 "%d", 实际 "%d"`, hookBodyLen, len(spacedHookBody)),
			fmt.Sprintf("请求体 排版差异: 第 1 行第 8 列起不同: 期望 %q, 实际 %q", hookBodyText, spacedHookBody))),
	},
	{
		name: "hook/没有收到", mutate: func(m *model) { m.hook, m.opts.hookTimeout = nil, 200*time.Millisecond },
		fatal: lit("等待 Hook /index/hook/on_publish 第 1 次超时（200ms），已收到该路径 0 次，全部 Hook 路径依次为 []"),
	},
	{
		name: "hook/Host规则不满足", mutate: func(m *model) { m.hookHost = "evil:1" },
		fatal: func(r scenarioRun) string {
			return fmt.Sprintf(`规范化 Hook /index/hook/on_publish 第 1 次: 规则 #1（InHeader("Host")）: 期望 "127.0.0.1:%d", 实际 "evil:1"（规则原因: Hook 地址随端口变化）`, r.hookPort)
		},
	},
}

// cliMutations 是第 5 条观测（命令行）上的变异。
var cliMutations = []mutation{
	{
		name: "cli/退出码不同", mutate: func(m *model) { m.cli.ExitCode = 1 },
		diff: lit(report(title5, "退出码: 期望 0, 实际 1")),
	},
	{
		name: "cli/标准输出不同", mutate: func(m *model) { m.cli.Stdout = []byte("MediaServer version 1.2.3\n--port 81\n") },
		diff: lit(report(title5, `stdout 第 2 行第 9 列起不同: 期望 "--port 80", 实际 "--port 81"`)),
	},
	{
		name: "cli/标准错误不再为空", mutate: func(m *model) { m.cli.Stderr = []byte("boom\n") },
		diff: lit(report(title5, `stderr 第 1 行第 1 列起不同: 期望 ""（内容到此结束）, 实际 "boom"`)),
	},
	{
		name: "cli/规则没有命中", mutate: func(m *model) { m.cli.Stdout = []byte("nothing to see\n") },
		fatal: lit(`规范化命令行观测 [--help]: 标准输出: 规则 #1（InStdout）没有命中任何值（规则原因: 版本号随构建变化）`),
	},
	{
		name: "cli/Shape规则不满足", mutate: func(m *model) { m.cli.Stdout = []byte("MediaServer version abc\n") },
		fatal: lit(`规范化命令行观测 [--help]: 标准输出: 规则 #1（InStdout）: 正则 "version (\\S+)" 匹配到的值: 实际 "abc" 不匹配 Shape "[0-9.]+"（规则原因: 版本号随构建变化）`),
	},
	{
		name: "cli/运行失败", mutate: func(m *model) { m.cliErr = errors.New("boom") },
		fatal: lit("运行命令行 [--help]: boom"),
	},
}

// 配置文件经过规则（secret 一行换成占位符）之后的内容，以及改了端口的版本。
const (
	normalizedConfig  = "[general]\nsecret=<ignored:secret>\nport=80\n"
	normalizedConfig1 = "[general]\nsecret=<ignored:secret>\nport=81\n"
)

// fileMutations 是第 6、7、8 条观测（文件）上的变异。
var fileMutations = []mutation{
	{
		name: "file/文件变成不存在", mutate: func(m *model) { delete(m.files, configFile) },
		diff: lit(report(title6, "存在: 期望 true, 实际 false",
			fmt.Sprintf("大小: 期望 %d, 实际 0", len(normalizedConfig)),
			fmt.Sprintf(`sha256: 期望 %q, 实际 ""`, sha256Hex([]byte(normalizedConfig))),
			`内容 第 1 行第 1 列起不同: 期望 "[general]", 实际 ""（内容到此结束）`)),
	},
	{
		name: "file/内容同长度不同", mutate: func(m *model) { m.files[configFile] = []byte(strings.Replace(configFileText, "port=80", "port=81", 1)) },
		diff: lit(report(title6,
			fmt.Sprintf("sha256: 期望 %q, 实际 %q", sha256Hex([]byte(normalizedConfig)), sha256Hex([]byte(normalizedConfig1))),
			`内容 第 3 行第 7 列起不同: 期望 "port=80", 实际 "port=81"`)),
	},
	{
		name: "file/二进制同长度不同", mutate: func(m *model) { m.files[binFile] = []byte{0x00, 0x01, 0x02, 0xfe} },
		diff: lit(report(title7, fmt.Sprintf("sha256: 期望 %q, 实际 %q", sha256Hex([]byte{0, 1, 2, 0xff}), sha256Hex([]byte{0, 1, 2, 0xfe})))),
	},
	{
		name: "file/二进制变长", mutate: func(m *model) { m.files[binFile] = []byte{0x00, 0x01, 0x02, 0xff, 0x00} },
		diff: lit(report(title7, "大小: 期望 4, 实际 5", fmt.Sprintf("sha256: 期望 %q, 实际 %q", sha256Hex([]byte{0, 1, 2, 0xff}), sha256Hex([]byte{0, 1, 2, 0xff, 0})))),
	},
	{
		name: "file/不存在的文件变成存在", mutate: func(m *model) { m.files[missFile] = []byte("x") },
		diff: lit(report(title8, "存在: 期望 false, 实际 true", "大小: 期望 0, 实际 1", fmt.Sprintf(`sha256: 期望 "", 实际 %q`, sha256Hex([]byte("x"))))),
	},
	{
		name: "file/内容规则Shape不满足", mutate: func(m *model) { m.files[configFile] = []byte("[general]\nsecret=XYZ\nport=80\n") },
		fatal: lit(`规范化文件观测 /opt/media/conf/config.ini: 文件内容: 规则 #1（InBody）: 正则 "secret=(.*)" 匹配到的值: 实际 "XYZ" 不匹配 Shape "[0-9a-f]{8}"（规则原因: 启动时随机生成）`),
	},
	{
		name: "file/内容规则没有命中", mutate: func(m *model) { m.files[configFile] = []byte("[general]\nport=80\n") },
		fatal: lit(`规范化文件观测 /opt/media/conf/config.ini: 文件内容: 规则 #1（InBody）没有命中任何值（规则原因: 启动时随机生成）`),
	},
	{
		name: "file/取文件出错", mutate: func(m *model) { m.copyErr = errors.New("boom") },
		fatal: lit("取远端文件 /opt/media/conf/config.ini: boom"),
	},
}

// connMutations 是第 9、10、11 条观测（长连接与原始请求）上的变异。
var connMutations = []mutation{
	{
		name: "conn/第二个请求换了新连接", mutate: func(m *model) { m.opts.secondConn = true },
		diff: lit(report(title10, "连接编号: 期望 1, 实际 0", "连接内请求序号: 期望 2, 实际 0")),
	},
	{
		name: "conn/第二个应答不同", mutate: editBody("/conn/2", func(string) string { return "TWO" }),
		diff: lit(report(title10, `响应体 第 1 行第 1 列起不同: 期望 "two", 实际 "TWO"`)),
	},
	{
		name: "conn/原始请求的字节不同", mutate: func(m *model) { m.opts.rawText = strings.Replace(rawRequestText, "X-Raw:  1", "X-Raw:  2", 1) },
		diff: lit(report(title11, `请求体 第 3 行第 9 列起不同: 期望 "X-Raw:  1\r", 实际 "X-Raw:  2\r"`)),
	},
}

// countMutations 是观测条数和顺序上的变异。
var countMutations = []mutation{
	{
		name: "count/多一条观测", mutate: func(m *model) { m.opts.extraHTTP = true },
		diff: lit("与金样不一致（共 1 处）:\n观测条数: 期望 11, 实际 12\n  多出 #12 http GET /extra"),
	},
	{
		name: "count/少一条观测", mutate: func(m *model) { m.opts.skipRaw = true },
		diff: lit("与金样不一致（共 1 处）:\n观测条数: 期望 11, 实际 10\n  缺少 #11 http RAW"),
	},
	{
		name: "count/命令行和文件顺序互换", mutate: func(m *model) { m.opts.swapCLIFile = true },
		diff: lit("与金样不一致（共 2 处）:\n观测 #5 种类: 期望 \"cli\", 实际 \"file\"\n观测 #6 种类: 期望 \"file\", 实际 \"cli\""),
	},
}
