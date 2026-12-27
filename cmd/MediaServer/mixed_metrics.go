//go:build zlmsoak

package main

import (
	"fmt"
	"os"
	"runtime"
	"time"
)

// init 只在混压构建中输出本进程的协程数，避免用测试进程的计数或对外开放诊断端口。
func init() {
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for range tick.C {
			if _, err := fmt.Fprintln(os.Stderr, "zlmsoak", time.Now().Unix(), runtime.NumGoroutine()); err != nil {
				panic(err)
			}
		}
	}()
}
