package ffmpeg

import (
	"strings"
	"testing"
)

// TestFormatSnapCmd 模板展开的规则：%s 依次换成三个参数，%% 是一个百分号，多余或少用的参数按 C 的 snprintf 处理。
func TestFormatSnapCmd(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, tpl, want string }{
		{"三个占位符", "%s -i %s -y -f mjpeg -frames:v 1 -an %s", "/bin/ff -i http://x/a -y -f mjpeg -frames:v 1 -an /out.jpeg"},
		{"百分号转义", "%s -vf scale=iw*50%% -i %s %s", "/bin/ff -vf scale=iw*50% -i http://x/a /out.jpeg"},
		{"少用参数直接忽略", "%s -i %s", "/bin/ff -i http://x/a"},
		{"多出的占位符取不到参数", "%s %s %s %s|", "/bin/ff http://x/a /out.jpeg |"},
		{"其他转换符原样保留", "%s %d %s", "/bin/ff %d http://x/a"},
		{"结尾单个百分号", "%s %", "/bin/ff %"},
		{"空模板", "", ""},
		{"没有占位符", "echo hi", "echo hi"},
	}
	for _, tc := range cases {
		if got := FormatSnapCmd(tc.tpl, "/bin/ff", "http://x/a", "/out.jpeg"); got != tc.want {
			t.Errorf("%s: 得到 %q，期望 %q", tc.name, got, tc.want)
		}
	}
}

// TestFormatSnapCmd_truncate 展开结果超过 2047 字节时截断，后面的参数（比如输出路径）被丢掉；刚好 2047 字节不截断。
func TestFormatSnapCmd_truncate(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 3000)
	got := FormatSnapCmd("%s -i %s -y %s", "ff", long, "/out.jpeg")
	if len(got) != snapCmdBufLimit || !strings.HasPrefix(got, "ff -i aaa") {
		t.Fatalf("长度 %d，期望 %d", len(got), snapCmdBufLimit)
	}
	if strings.Contains(got, "/out.jpeg") {
		t.Error("被截断的部分不应出现输出路径")
	}
	exact := strings.Repeat("b", snapCmdBufLimit)
	if got := FormatSnapCmd("%s", exact, "", ""); got != exact {
		t.Errorf("刚好 %d 字节不应截断，得到长度 %d", snapCmdBufLimit, len(got))
	}
}
