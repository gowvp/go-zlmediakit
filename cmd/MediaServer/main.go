package main

import (
	"os"

	"github.com/gowvp/go-zlmediakit/internal/app"
)

// main 是 MediaServer 可执行文件的入口，把命令行参数（不含程序名）交给 app.Main，用它返回的退出码结束进程。
func main() {
	configureRuntimeGC()
	os.Exit(app.Main(os.Args[1:], os.Stdout))
}
