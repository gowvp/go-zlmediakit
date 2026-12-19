package ffmpeg

import "strings"

// snapCmdBufLimit 是官方版展开 ffmpeg.snap 模板时命令行缓冲区能放下的字节数：
// 缓冲区共 2048 字节，最后一个留给字符串结尾，所以最多 2047 字节，超出的部分直接丢弃。
const snapCmdBufLimit = 2047

// FormatSnapCmd 按 ffmpeg.snap 模板拼出整条命令行：模板里依次出现的 %s 分别换成 FFmpeg 路径、播放地址、输出文件路径，
// %% 是一个 % 字符。官方版用 C 的 snprintf 展开，所以多余的 %s 取不到参数（官方版是未定义行为，这里换成空串），
// 少用的参数直接忽略，其他以 % 开头的写法原样保留；展开结果超过 2047 字节时截断。
func FormatSnapCmd(tpl, bin, playURL, outPath string) string {
	params := [...]string{bin, playURL, outPath}
	var b strings.Builder
	next := 0
	for i := 0; i < len(tpl); i++ {
		if tpl[i] != '%' || i+1 >= len(tpl) {
			b.WriteByte(tpl[i])
			continue
		}
		switch tpl[i+1] {
		case 's':
			if next < len(params) {
				b.WriteString(params[next])
			}
			next++
			i++
		case '%':
			b.WriteByte('%')
			i++
		default:
			b.WriteByte('%')
		}
	}
	return b.String()[:min(b.Len(), snapCmdBufLimit)]
}
