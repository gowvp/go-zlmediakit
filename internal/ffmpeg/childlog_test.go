package ffmpeg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLogFileName 日志文件名：Unix 后缀是子进程号，Windows 后缀是毫秒时间戳。
func TestLogFileName(t *testing.T) {
	t.Parallel()
	if got := logFileName("/var/log/ffmpeg.log", false, 4321, 1700000000123); got != "/var/log/ffmpeg.log.4321" {
		t.Errorf("Unix 文件名 %q", got)
	}
	if got := logFileName("/var/log/ffmpeg.log", true, 4321, 1700000000123); got != "/var/log/ffmpeg.log.1700000000123" {
		t.Errorf("Windows 文件名 %q", got)
	}
}

// TestFormatLogHeader 日志头的两种写法逐字节对照官方版：Unix 有参数列表和分隔行，Windows 只有一行。
func TestFormatLogHeader(t *testing.T) {
	t.Parallel()
	args := []string{"/bin/ffmpeg", "-i", "a b"}
	wantUnix := "\r\n#### pid=42,cmd=/bin/ffmpeg -i 'a b' #####\r\n" +
		"\r\n#### args #####\r\n" +
		"arg[0]: /bin/ffmpeg\r\narg[1]: -i\r\narg[2]: a b\r\narg[3]: null\r\n" +
		"\r\n#### process log #####\r\n"
	if got := formatLogHeader(false, 42, "/bin/ffmpeg -i 'a b'", args); got != wantUnix {
		t.Errorf("Unix 日志头:\n%q\n期望:\n%q", got, wantUnix)
	}
	wantWindows := "\r\n\r\n#### pid=42,cmd=ffmpeg.exe -i x #####\r\n\r\n"
	if got := formatLogHeader(true, 42, "ffmpeg.exe -i x", nil); got != wantWindows {
		t.Errorf("Windows 日志头:\n%q\n期望:\n%q", got, wantWindows)
	}
	if got := formatLogHeader(false, 1, "", nil); !strings.Contains(got, "arg[0]: null\r\n") {
		t.Errorf("没有参数时也应有结尾的 null 行: %q", got)
	}
}

// TestParseError_logText 切分失败写进日志的那一句格式固定，末尾没有换行。
func TestParseError_logText(t *testing.T) {
	t.Parallel()
	e := &ParseError{Msg: errOpenSingleQuote, Pos: 4}
	if got, want := e.Error(), "parse cmd line failed: 缺少配对的单引号（'）, pos: 4"; got != want {
		t.Errorf("%q，期望 %q", got, want)
	}
}

// TestOpenChildLog_discardAndFile 没配日志路径时丢弃全部内容；配了就追加写到 base.<pid>，目录不存在会创建。
func TestOpenChildLog_discardAndFile(t *testing.T) {
	t.Parallel()
	discard := openChildLog("", 1)
	if n, err := discard.Write([]byte("abc")); n != 3 || err != nil {
		t.Errorf("丢弃模式应报告写入成功: %d %v", n, err)
	}
	discard.close()

	base := filepath.Join(t.TempDir(), "a", "b", "ffmpeg.log")
	lg := openChildLog(base, 7)
	lg.writeText("one;")
	lg.close()
	lg = openChildLog(base, 7)
	lg.writeText("two")
	lg.close()
	matches, err := filepath.Glob(base + ".*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("日志文件 %v err=%v", matches, err)
	}
	data, err := os.ReadFile(matches[0])
	if err != nil || string(data) != "one;two" {
		t.Fatalf("应追加写入: %q err=%v", data, err)
	}
}
