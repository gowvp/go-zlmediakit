package bad

import (
	"os"
	"strconv"
)

// Discards 汇集几种丢弃错误的写法。
func Discards(f *os.File) {
	_ = f.Close()
	n, _ := strconv.Atoi("1")
	println(n)
	_ = f.Sync() // 尽力清理：
	_ = f.Sync() // 尽力清理 没有冒号
	_, _ = f.Write(
		[]byte("x"),
	)
}
