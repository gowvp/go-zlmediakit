package good

import (
	"os"
	"strings"
)

// Helper 是带中文注释的类型下的方法承载者。
type Helper struct{}

// Documented 是一个带中文注释的普通函数。
func Documented() {}

// Method 是一个带中文注释的方法。
func (h Helper) Method() {}

// Closer 演示：丢弃错误但行尾写了原因，放行。
func Closer(f *os.File) {
	_ = f.Close() // 尽力清理：只读文件，关闭失败无需处理
}

// NonError 演示：strings.Cut 最后一个返回值是 bool，不是 error，丢弃不算违规。
func NonError(s string) string {
	before, _, _ := strings.Cut(s, "=")
	return before
}

// NotCalls 演示：赋给 _ 的不是调用结果（类型断言、普通变量、range），不算丢弃错误。
func NotCalls(x any, list []int) int {
	v, _ := x.(int)
	unused := v
	_ = unused
	total := 0
	for _, n := range list {
		total += n
	}
	return total
}

// Literal 演示：函数字面量不是函数声明，不需要注释。
func Literal() func() {
	return func() {}
}

// ExternalDecl 没有函数体，也需要注释；这里有注释所以放行。
func ExternalDecl(x int) int
