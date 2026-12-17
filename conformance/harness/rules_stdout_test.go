package harness

import (
	"fmt"
	"strings"
	"testing"
)

// helpThreadsRules 是 conformance/env_rules.go 里 helpThreadsRules 的副本：
// 这里用真实的 --help 文本检验规则引擎对它的行为；规则本身对不对，最终由官方版录制和比对三次来证明。
func helpThreadsRules() []Rule {
	return []Rule{{
		In: InStdout, Regex: `--threads +有参 +默认:([0-9]+ {2,})选填`, Shape: `[0-9]+ {2,}`, Tag: "threads",
		Reason: "-t 的默认值是机器的逻辑 CPU 数",
	}}
}

// helpDefaultColumnWidth 是官方版 --help 里“默认:”后面那一列的宽度：最长的默认值（default.pem 的路径）加两个空格。
const helpDefaultColumnWidth = 28

// helpText 生成官方版 --help 的 -t 一行前后的文本，threads 是 -t 的默认值，数字后面补空格对齐到列宽。
func helpText(threads string) string {
	pad := strings.Repeat(" ", helpDefaultColumnWidth-len(threads))
	return "  -s  --ssl        有参  默认:/opt/media/bin/default.pem  选填  ssl证书文件或文件夹,支持p12/pem类型\n" +
		fmt.Sprintf("  -t  --threads    有参  默认:%s%s选填  启动事件触发线程数\n", threads, pad) +
		"      --affinity   有参  默认:1                           选填  是否启动cpu亲和性设置\n"
}

// helpThreadsWant 是 -t 一行被规范化之后的期望文本。
const helpThreadsWant = "  -s  --ssl        有参  默认:/opt/media/bin/default.pem  选填  ssl证书文件或文件夹,支持p12/pem类型\n" +
	"  -t  --threads    有参  默认:<ignored:threads>选填  启动事件触发线程数\n" +
	"      --affinity   有参  默认:1                           选填  是否启动cpu亲和性设置\n"

// TestApplyTextRules_helpThreads 不论线程数是一位还是多位数（补的空格数随之变化），
// -t 的默认值都被规范化成同一个占位文本，其他行保持原样。
func TestApplyTextRules_helpThreads(t *testing.T) {
	rules := mustCompile(t, helpThreadsRules()...)
	for _, threads := range []string{"1", "6", "16", "128"} {
		t.Run("线程数"+threads, func(t *testing.T) {
			got, err := applyTextRules([]byte(helpText(threads)), rules, whereStdout, testVars())
			if err != nil || string(got) != helpThreadsWant {
				t.Fatalf("规范化结果不符\n期望: %q\n实际: %q（%v）", helpThreadsWant, got, err)
			}
		})
	}
}

// helpThreadsBadCases 是 -t 一行被破坏时必须被发现的情形：规则一个值都没命中就要报错，不能悄悄放过。
var helpThreadsBadCases = []struct {
	name string
	text string
}{
	{name: "没有-t一行", text: "  -s  --ssl        有参  默认:/opt/media/bin/default.pem  选填  ssl证书文件或文件夹,支持p12/pem类型\n"},
	{name: "默认值不是数字", text: "  -t  --threads    有参  默认:auto                        选填  启动事件触发线程数\n"},
	{name: "默认值为空", text: "  -t  --threads    有参  默认:                            选填  启动事件触发线程数\n"},
	{name: "数字和说明列之间缺少间隔", text: "  -t  --threads    有参  默认:6 选填  启动事件触发线程数\n"},
	{name: "-t变成无参", text: "  -t  --threads    无参  默认:6                           选填  启动事件触发线程数\n"},
}

// TestApplyTextRules_helpThreadsBroken -t 一行缺失或格式被破坏时，规则报“没有命中任何值”。
func TestApplyTextRules_helpThreadsBroken(t *testing.T) {
	rules := mustCompile(t, helpThreadsRules()...)
	const wantErr = "规则 #1（InStdout）没有命中任何值（规则原因: -t 的默认值是机器的逻辑 CPU 数）"
	for _, tc := range helpThreadsBadCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := applyTextRules([]byte(tc.text), rules, whereStdout, testVars())
			if err == nil || err.Error() != wantErr {
				t.Fatalf("错误文本不符\n期望: %s\n实际: %v", wantErr, err)
			}
		})
	}
}
