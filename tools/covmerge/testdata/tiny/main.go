// tiny 是 covmerge 测试用的小程序：参数 a 只走 branchA，其余只走 branchB，
// 这样两次运行各自只覆盖一部分语句，合并后覆盖更多。
package main

import (
	"fmt"
	"os"
)

// main 按第一个参数选择分支。
func main() {
	if len(os.Args) > 1 && os.Args[1] == "a" {
		branchA()
		return
	}
	branchB()
}

// branchA 是参数 a 走的分支。
func branchA() {
	x := 1
	x++
	x *= 3
	fmt.Println("a", x)
}

// branchB 是其它参数走的分支。
func branchB() {
	y := 2
	y--
	y += 7
	fmt.Println("b", y)
}
