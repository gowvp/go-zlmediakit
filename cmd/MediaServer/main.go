package main

import (
	"fmt"
	"os"
)

// main 是 MediaServer 可执行文件的入口，对应上游 server/main.cpp；当前只向标准输出说明服务尚未实现并以退出码 1 结束，完整启动逻辑由后续功能卡实现。
func main() {
	fmt.Println("MediaServer 尚未实现")
	os.Exit(1)
}
