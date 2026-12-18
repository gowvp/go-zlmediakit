// 命令 lintfuncs 按 AGENTS.md 的写作规矩检查 Go 源码，规则见 tools/lintfuncs 包说明。
//
// 用法：go run ./tools/lintfuncs/cmd/lintfuncs <目录或文件>...
// 有违规时逐条打印「文件:行 规则 说明」并以退出码 1 结束；无违规时无输出、退出码 0；
// 参数错误或读取、解析失败时退出码为 2。
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/gowvp/go-zlmediakit/tools/lintfuncs"
)

// main 解析参数、调用检查库并把结果翻译成退出码。
func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run 是 main 的可测试部分：返回进程退出码，不直接退出。
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "用法: lintfuncs <目录或文件>...")
		return 2
	}
	findings, err := lintfuncs.CheckPaths(args...)
	if err != nil {
		fmt.Fprintf(stderr, "lintfuncs: %v\n", err)
		return 2
	}
	for _, f := range findings {
		fmt.Fprintln(stdout, f)
	}
	if len(findings) > 0 {
		fmt.Fprintf(stderr, "共 %d 处问题\n", len(findings))
		return 1
	}
	return 0
}
