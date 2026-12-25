//go:build !gozlm_release

package main

// runtimeGCDefault 是Go运行时的开发环境原始缺省值。
const runtimeGCDefault = 100

// configureRuntimeGC 保持非发布构建的运行时配置不变。
func configureRuntimeGC() {}
