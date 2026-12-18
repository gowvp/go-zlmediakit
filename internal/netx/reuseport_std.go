//go:build darwin || (linux && !(386 || amd64 || arm))

package netx

import "syscall"

// soReusePort 是 SO_REUSEPORT 的套接字选项号。这些平台的标准库 syscall 已经导出了它
// （包括 mips 系 Linux 的特殊取值），直接用标准库的值，不自己写数字。
const soReusePort = syscall.SO_REUSEPORT
