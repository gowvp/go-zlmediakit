//go:build gozlm_release

package main

import (
	"os"
	"runtime/debug"
)

// runtimeGCDefault 是发布二进制未指定GOGC时的选择，不改变Go工具链或嵌入式调用方的默认。
const runtimeGCDefault = 70

// configureRuntimeGC 仅在发布程序启动且用户未显式设置GOGC时应用内置GC目标。
func configureRuntimeGC() {
	if _, explicit := os.LookupEnv("GOGC"); !explicit {
		debug.SetGCPercent(runtimeGCDefault)
	}
}
