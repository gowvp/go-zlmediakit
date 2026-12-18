// covprog 是覆盖率开关的测试替身：只有一个 main，模拟 MediaServer 对停止信号的两种反应。
// 环境变量 COVPROG_MODE=exit（默认）收到中断信号后从 main 正常返回；COVPROG_MODE=ignore 忽略信号一直睡眠。
package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// ignoreSleep 是 ignore 模式下睡眠的时长；测试里进程会在这之前被强杀。
const ignoreSleep = time.Minute

// main 先打印 ready 告诉测试“信号处理已装好”，再按模式等待或睡眠。
func main() {
	if os.Getenv("COVPROG_MODE") == "ignore" {
		signal.Ignore(os.Interrupt, syscall.SIGTERM)
		fmt.Println("ready")
		time.Sleep(ignoreSleep)
		return
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	fmt.Println("ready")
	<-ch
}
