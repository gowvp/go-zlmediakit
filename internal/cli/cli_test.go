package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// testEnv 是和官方版 Docker 镜像一致的运行环境：程序放在 /opt/media/bin/，机器有 6 个逻辑 CPU。
var testEnv = Env{ExeDir: "/opt/media/bin/", CPUs: 6}

// goldenStdout 读出金样里记录的标准输出文本。
func goldenStdout(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "conformance", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Observations []struct {
			Stdout string `json:"stdout_text"`
		} `json:"observations"`
	}
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	return g.Observations[0].Stdout
}

// TestParseHelpAndVersionText 用金样核对 --help 和 -v 的完整输出和退出码。
// --help 金样里 -t 的默认值被规则抹掉了（它随机器 CPU 数变化），这里按 6 个 CPU 还原后逐字比对。
func TestParseHelpAndVersionText(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("-d 选项在 Windows 上不存在，--help 输出与金样不同")
	}
	_, out := Parse([]string{"--help"}, testEnv)
	if out == nil || out.Code != 255 {
		t.Fatalf("--help 的结果不对: %+v", out)
	}
	want := goldenStdout(t, "TestCLI_help")
	if strings.Contains(want, "<ignored:") {
		// 金样里数字后面补的空格也被圈进了占位符：6 后面补到 26 列再加 2 个分隔空格。
		want = strings.Replace(want, "<ignored:threads>", "6"+strings.Repeat(" ", 25+2), 1)
	}
	if out.Out != want {
		t.Errorf("--help 输出不一致\n得到:\n%s\n期望:\n%s", out.Out, want)
	}

	_, out = Parse([]string{"-v"}, testEnv)
	if out == nil || out.Code != 0 || out.Out != goldenStdout(t, "TestCLI_versionFlag") {
		t.Errorf("-v 的结果不对: %+v", out)
	}
}

// TestParseDefaults 不带参数时全部取默认值。
func TestParseDefaults(t *testing.T) {
	o, out := Parse(nil, testEnv)
	if out != nil {
		t.Fatalf("不该提前退出: %+v", out)
	}
	want := Options{
		Level: 1, MaxDay: 7, Config: "/opt/media/bin/config.ini", SSL: "/opt/media/bin/default.pem",
		Threads: 6, Affinity: true, LogSlice: 100, LogSizeMB: 256, LogDir: "/opt/media/bin/log/",
	}
	if o != want {
		t.Errorf("默认值 = %+v，期望 %+v", o, want)
	}
}

// TestParseForms 覆盖不同参数写法与非法取值，用非默认值检查日志切片数量和容量有没有读错。
func TestParseForms(t *testing.T) {
	tests := []struct {
		name string
		args []string
		pick func(Options) any
		want any
	}{
		{"短选项空格值", []string{"-l", "3"}, func(o Options) any { return o.Level }, 3},
		{"短选项紧跟值", []string{"-l3"}, func(o Options) any { return o.Level }, 3},
		{"长选项等号", []string{"--level=4"}, func(o Options) any { return o.Level }, 4},
		{"长选项空格", []string{"--level", "2"}, func(o Options) any { return o.Level }, 2},
		{"长选项唯一前缀", []string{"--lev", "0"}, func(o Options) any { return o.Level }, 0},
		{"等级超上限夹到4", []string{"-l", "9"}, func(o Options) any { return o.Level }, 4},
		{"等级负数夹到0", []string{"-l", "-5"}, func(o Options) any { return o.Level }, 0},
		{"等级非数字当0", []string{"-l", "abc"}, func(o Options) any { return o.Level }, 0},
		{"重复选项取第一个", []string{"-l", "3", "-l", "4"}, func(o Options) any { return o.Level }, 3},
		{"合并短选项", []string{"-dm5"}, func(o Options) any { return o.MaxDay }, 5},
		{"合并后有daemon", []string{"-dm5"}, func(o Options) any { return o.Daemon }, true},
		{"非选项参数被忽略", []string{"foo", "-t", "2", "bar"}, func(o Options) any { return o.Threads }, 2},
		{"双横线之后不解析", []string{"--", "-t", "2"}, func(o Options) any { return o.Threads }, 6},
		{"threads为0", []string{"-t", "0"}, func(o Options) any { return o.Threads }, 0},
		{"affinity为0", []string{"--affinity=0"}, func(o Options) any { return o.Affinity }, false},
		{"配置路径", []string{"-c", "/x/y.ini"}, func(o Options) any { return o.Config }, "/x/y.ini"},
		{"日志切片个数", []string{"--log-slice=7"}, func(o Options) any { return o.LogSlice }, 7},
		{"日志切片容量", []string{"--log-size", "32"}, func(o Options) any { return o.LogSizeMB }, 32},
		{"日志目录", []string{"--log-dir", "/tmp/l/"}, func(o Options) any { return o.LogDir }, "/tmp/l/"},
		{"单个连字符是非选项", []string{"-", "-m", "3"}, func(o Options) any { return o.MaxDay }, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o, out := Parse(tt.args, testEnv)
			if out != nil {
				t.Fatalf("不该提前退出: %+v", out)
			}
			if got := tt.pick(o); got != tt.want {
				t.Errorf("得到 %v，期望 %v", got, tt.want)
			}
		})
	}
}

// TestParseErrors 未识别的选项、缺少值、歧义前缀等都输出同一句提示，退出码 255。
func TestParseErrors(t *testing.T) {
	const msg = "  未识别的选项,输入\"-h\"获取帮助.\n"
	for _, args := range [][]string{
		{"--bogus"}, {"-x"}, {"-l"}, {"--level"}, {"--log"}, {"--daemon=1"}, {"--" + "="}, {"--l"}, {"-dx"},
	} {
		_, out := Parse(args, testEnv)
		if out == nil || out.Code != 255 || out.Out != msg {
			t.Errorf("%v: 结果 %+v，期望退出码 255 和提示", args, out)
		}
	}
}

// TestParseOrder 选项按出现顺序处理：先出现的 -v/-h 先生效，错误选项在它们之后则不影响。
func TestParseOrder(t *testing.T) {
	if _, out := Parse([]string{"-v", "-h"}, testEnv); out == nil || out.Code != 0 {
		t.Errorf("-v -h 应先打印版本并以 0 退出: %+v", out)
	}
	if _, out := Parse([]string{"-h", "-v"}, testEnv); out == nil || out.Code != 255 || !strings.Contains(out.Out, "--help") {
		t.Errorf("-h -v 应先打印帮助并以 255 退出: %+v", out)
	}
	if _, out := Parse([]string{"-v", "--bogus"}, testEnv); out == nil || out.Code != 0 {
		t.Errorf("-v 在错误选项之前，应打印版本并以 0 退出: %+v", out)
	}
	if _, out := Parse([]string{"--bogus", "-v"}, testEnv); out == nil || out.Code != 255 {
		t.Errorf("错误选项在 -v 之前，应报错: %+v", out)
	}
}

// TestAtoiTruthy 覆盖数字和开关的宽松解析。
func TestAtoiTruthy(t *testing.T) {
	for in, want := range map[string]int{"12": 12, "  7x": 7, "+3": 3, "-4": -4, "x": 0, "": 0, "-": 0} {
		if got := atoi(in); got != want {
			t.Errorf("atoi(%q) = %d，期望 %d", in, got, want)
		}
	}
	for in, want := range map[string]bool{"1": true, "0": false, "": false, "false": false, "FALSE": false, "yes": true} {
		if got := truthy(in); got != want {
			t.Errorf("truthy(%q) = %v，期望 %v", in, got, want)
		}
	}
}
