package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestCLI_help 录制官方镜像 ./MediaServer --help 的标准输出金样，退出码是真实的 255；
// -t 的默认值随机器的 CPU 数变化，用规则规范化，其余各行逐字比对。
func TestCLI_help(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "实现 --help 后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{NoServer: true})
	c.CLI([]string{"--help"}, helpThreadsRules()...)
}

// TestCLI_versionFlag 录制 -v 输出并与 amd64 构建信息逐字比对。
func TestCLI_versionFlag(t *testing.T) {
	harness.PendingGo(t, "ZLM-55", "实现 -v 后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{NoServer: true})
	c.CLI([]string{"-v"})
}
