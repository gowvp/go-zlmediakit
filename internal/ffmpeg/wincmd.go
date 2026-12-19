package ffmpeg

import "strings"

// windowsProgram 取出整条命令行里要执行的程序：命令行以双引号开头就取到下一个双引号，否则取到第一个空格或制表符。
// 官方版在 Windows 上把整条命令行交给 CreateProcess，系统也是这样确定可执行文件的（Windows 专用，写在这里是为了
// 在所有平台上都能单元测试）。
func windowsProgram(cmdLine string) string {
	s := strings.TrimLeft(cmdLine, " \t")
	if rest, ok := strings.CutPrefix(s, `"`); ok {
		prog, _, _ := strings.Cut(rest, `"`)
		return prog
	}
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		return s[:i]
	}
	return s
}
