//go:build windows

package netx

import "syscall"

// windowsNames 是 Windows 错误码（Winsock 的 WSAE* 和系统的 ERROR_*）到 libuv 错误名的对照，
// 数值和对应关系来自上游 get_uv_error 的 Windows 分支。Go 的 syscall 包只定义了其中几个 WSA 常量，
// 所以这里直接写数值。
var windowsNames = map[syscall.Errno]string{
	5:     "EPERM",           // ERROR_ACCESS_DENIED
	2:     "ENOENT",          // ERROR_FILE_NOT_FOUND
	3:     "ENOENT",          // ERROR_PATH_NOT_FOUND
	64:    "ECONNRESET",      // ERROR_NETNAME_DELETED
	80:    "EEXIST",          // ERROR_FILE_EXISTS
	109:   eofName,           // ERROR_BROKEN_PIPE
	111:   "EFAULT",          // ERROR_BUFFER_OVERFLOW
	122:   "EINVAL",          // ERROR_INSUFFICIENT_BUFFER
	126:   "ENOENT",          // ERROR_MOD_NOT_FOUND
	145:   "ENOTEMPTY",       // ERROR_DIR_NOT_EMPTY
	183:   "EEXIST",          // ERROR_ALREADY_EXISTS
	995:   "ECANCELED",       // ERROR_OPERATION_ABORTED
	1314:  "EPERM",           // ERROR_PRIVILEGE_NOT_HELD
	10004: "ECANCELED",       // WSAEINTR
	10013: "EACCES",          // WSAEACCES
	10014: "EFAULT",          // WSAEFAULT
	10022: "EINVAL",          // WSAEINVAL
	10024: "EMFILE",          // WSAEMFILE
	10035: "EAGAIN",          // WSAEWOULDBLOCK
	10037: "EALREADY",        // WSAEALREADY
	10038: "ENOTSOCK",        // WSAENOTSOCK
	10040: "EMSGSIZE",        // WSAEMSGSIZE
	10043: "EPROTONOSUPPORT", // WSAEPROTONOSUPPORT
	10044: "EINVAL",          // WSAESOCKTNOSUPPORT
	10046: "EINVAL",          // WSAEPFNOSUPPORT
	10047: "EAFNOSUPPORT",    // WSAEAFNOSUPPORT
	10048: "EADDRINUSE",      // WSAEADDRINUSE
	10049: "EADDRNOTAVAIL",   // WSAEADDRNOTAVAIL
	10051: "ENETUNREACH",     // WSAENETUNREACH
	10053: "ECONNABORTED",    // WSAECONNABORTED
	10054: "ECONNRESET",      // WSAECONNRESET
	10055: "ENOBUFS",         // WSAENOBUFS
	10056: "EISCONN",         // WSAEISCONN
	10057: "ENOTCONN",        // WSAENOTCONN
	10058: "EPIPE",           // WSAESHUTDOWN
	10060: "ETIMEDOUT",       // WSAETIMEDOUT
	10061: "ECONNREFUSED",    // WSAECONNREFUSED
	10065: "EHOSTUNREACH",    // WSAEHOSTUNREACH
	11001: "ENOENT",          // WSAHOST_NOT_FOUND
	11004: "ENOENT",          // WSANO_DATA
}

// normalizeAgain 在 Windows 上不需要把别的码并进 EAGAIN：官方版的 Windows 分支里
// WSAEWOULDBLOCK 本身就是 EAGAIN，WSAENOBUFS 仍是 ENOBUFS，都已在对照表里。
func normalizeAgain(syscall.Errno) bool { return false }

// platformName 先查 Windows 错误码表，再查 Go 在 Windows 上自造的 POSIX 风格错误码。
func platformName(e syscall.Errno) (string, bool) {
	if name, ok := windowsNames[e]; ok {
		return name, true
	}
	name, ok := posixNames[e]
	return name, ok
}

// unknownCode 是查不到文字时 "Unknown system error N" 里的 N：官方版 Windows 分支原样返回系统错误码。
func unknownCode(e syscall.Errno) int { return int(e) }
