//go:build !windows

package netx

import "syscall"

// normalizeAgain 判断错误码是不是要当成 EAGAIN 处理：官方版为了兼容各平台，
// 把 EINPROGRESS、EWOULDBLOCK、ENOBUFS（macOS 上实测会出现）统一成 EAGAIN。
func normalizeAgain(e syscall.Errno) bool {
	return e == syscall.EWOULDBLOCK || e == syscall.EINPROGRESS || e == syscall.ENOBUFS
}

// platformName 查系统错误码对应的 libuv 错误名。
func platformName(e syscall.Errno) (string, bool) {
	name, ok := posixNames[e]
	return name, ok
}

// unknownCode 是查不到文字时 "Unknown system error N" 里的 N：libuv 在类 Unix 系统上用负的错误码。
func unknownCode(e syscall.Errno) int { return -int(e) }
