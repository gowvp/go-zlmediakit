package shell

import (
	"maps"
	"strings"
	"testing"
)

// helpMarker 是帮助文本里一定会出现的文字（-h 的说明），用来判断解析结果是不是帮助。
const helpMarker = "打印此信息"

// testOptions 是解析用例共用的选项表：-l/--list 和 -t/--status 无参，-s/--stream 有参；
// status 和 stream 有相同的前缀 st，用来造出有歧义的缩写。解析器自带的 -h/--help 不用写在表里。
func testOptions() []option {
	return []option{
		{short: 'l', long: "list", desc: "列出"},
		{short: 's', long: "stream", hasArg: true, desc: "流名"},
		{short: 't', long: "status", desc: "状态"},
	}
}

// TestParseOptions_values 各种写法下选项和值的取法：短选项、值紧跟在后面、几个短选项连写、长选项、等号、唯一前缀缩写，
// 同一个选项出现多次只认第一次，不是选项的参数被跳过，双横线之后不再解析。
func TestParseOptions_values(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		want map[string]string
	}{
		{"没有参数", nil, map[string]string{}},
		{"无参短选项", []string{"-l"}, map[string]string{"list": ""}},
		{"有参短选项取下一个参数", []string{"-s", "a"}, map[string]string{"stream": "a"}},
		{"值紧跟在短选项后面", []string{"-sa"}, map[string]string{"stream": "a"}},
		{"几个短选项连写", []string{"-lts", "a"}, map[string]string{"list": "", "status": "", "stream": "a"}},
		{"长选项", []string{"--list"}, map[string]string{"list": ""}},
		{"长选项的值在下一个参数", []string{"--stream", "a"}, map[string]string{"stream": "a"}},
		{"长选项用等号给值", []string{"--stream=a"}, map[string]string{"stream": "a"}},
		{"长选项的唯一前缀", []string{"--str", "a"}, map[string]string{"stream": "a"}},
		{"同一个选项只认第一次", []string{"-s", "a", "--stream=b", "-sc"}, map[string]string{"stream": "a"}},
		{"不是选项的参数被跳过", []string{"x", "-l", "-", "y"}, map[string]string{"list": ""}},
		{"双横线之后不再解析", []string{"-l", "--", "-s", "a"}, map[string]string{"list": ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseOptions(testOptions(), tc.argv)
			if err != nil || !maps.Equal(got, tc.want) {
				t.Errorf("parseOptions(%q) = %v, %v，期望 %v", tc.argv, got, err, tc.want)
			}
		})
	}
}

// TestParseOptions_errors 解析失败的情形：未知的短选项和长选项、有参选项缺值、无参长选项带等号、有歧义的缩写，
// 错误文字统一是「未识别的选项」；出错之前已经解析出的结果不返回。
func TestParseOptions_errors(t *testing.T) {
	cases := []struct {
		name string
		argv []string
	}{
		{"未知短选项", []string{"-x"}},
		{"连写里有未知短选项", []string{"-lx"}},
		{"未知长选项", []string{"--nope"}},
		{"有参短选项缺值", []string{"-s"}},
		{"有参长选项缺值", []string{"--stream"}},
		{"连写的最后一个有参选项缺值", []string{"-ls"}},
		{"无参长选项带等号", []string{"--list=1"}},
		{"有歧义的长选项缩写", []string{"--st", "a"}},
		{"错误之前的结果不返回", []string{"-l", "-x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseOptions(testOptions(), tc.argv)
			if err == nil || err.Error() != errUnknownOptText || got != nil {
				t.Errorf("parseOptions(%q) = %v, %v，期望 nil 加「未识别的选项」", tc.argv, got, err)
			}
		})
	}
}

// TestParseOptions_help 帮助：-h、--help 和唯一缩写 --he 都返回帮助文本，排在别的选项前后都一样，连写里的 -h 之后的内容不再看；
// 等号写法 --help=1、--he=1 是未识别的选项，而 -h=1 是 -h 加上两个字符，仍然是帮助。
func TestParseOptions_help(t *testing.T) {
	for _, argv := range [][]string{{"-h"}, {"--help"}, {"--he"}, {"-l", "-h"}, {"-h", "-x"}, {"-lh", "-x"}, {"-h=1"}} {
		_, err := parseOptions(testOptions(), argv)
		if err == nil || !strings.Contains(err.Error(), helpMarker) {
			t.Errorf("parseOptions(%q) 应该返回帮助文本，得到 %v", argv, err)
		}
	}
	for _, argv := range [][]string{{"--help=1"}, {"--he=1"}} {
		if _, err := parseOptions(testOptions(), argv); err == nil || err.Error() != errUnknownOptText {
			t.Errorf("parseOptions(%q) 应该是未识别的选项，得到 %v", argv, err)
		}
	}
}

// TestFormatHelp 帮助文本每个选项一行：「  -短  --长名（补空格对齐）  有参或无参  默认:null  选填  说明」，以换行结尾；第一行总是自带的 -h。
func TestFormatHelp(t *testing.T) {
	opts := append([]option{{short: 'h', long: "help", desc: helpMarker}}, testOptions()...)
	want := "  -h  --help    无参  默认:null  选填  打印此信息\n" +
		"  -l  --list    无参  默认:null  选填  列出\n" +
		"  -s  --stream  有参  默认:null  选填  流名\n" +
		"  -t  --status  无参  默认:null  选填  状态\n"
	if got := formatHelp(opts); got != want {
		t.Errorf("帮助文本不对:\n%q\n期望:\n%q", got, want)
	}
}
