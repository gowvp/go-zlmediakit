//go:build !(linux || darwin)

package netx

import "syscall"

// reuseControl 在 Linux、macOS 以外的系统上什么都不设置：Windows 的 SO_REUSEADDR 允许抢占别人的端口，
// 不能当地址复用用，也没有 SO_REUSEPORT。
func reuseControl(_, _ string, _ syscall.RawConn) error { return nil }
