package conformance

import (
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestCLI_help 录制官方镜像 ./MediaServer --help 的标准输出金样，退出码是真实的 255；
// -t 的默认值随机器的 CPU 数变化，用规则规范化，其余各行逐字比对。
func TestCLI_help(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NoServer: true})
	c.CLI([]string{"--help"}, helpThreadsRules()...)
}

// TestCLI_versionFlag 录制 -v 输出并与 amd64 构建信息逐字比对。
func TestCLI_versionFlag(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NoServer: true})
	c.CLI([]string{"-v"})
}

// TestCLI_parseEdgeCases 录制命令行解析的边界：未识别选项、缺值、歧义前缀、长选项缩写、
// 选项合并，以及 -h/-v 谁先出现谁先生效。这些都是「输出后立即退出」的情形，不会真的启动服务。
func TestCLI_parseEdgeCases(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NoServer: true})
	for _, args := range [][]string{
		{"--bogus"}, {"-x"}, {"-l"}, {"--level"}, {"--log"}, {"--daemon=1"}, {"-dx"},
		{"--version=1"}, {"--vers"}, {"-v", "-h"}, {"--bogus", "-v"}, {"-v", "--bogus"},
	} {
		c.Note(strings.Join(args, " "))
		c.CLI(args)
	}
	for _, args := range [][]string{{"-h", "-v"}, {"--he"}, {"-dh"}, {"-hv"}, {"foo", "-h"}} {
		c.Note(strings.Join(args, " "))
		c.CLI(args, helpThreadsRules()...)
	}
}
