package netx

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
)

const (
	// unknownName 是 libuv 里「未知错误」的名字，Go 错误里没有任何系统错误码可用时用它的文字。
	unknownName = "UNKNOWN"
	// eofName 是连接被对端正常关闭对应的名字。
	eofName = "EOF"
)

// uvTexts 是 libuv 错误名到官方版错误文字的对照表（上游 uv_errno.h 的 UV_ERRNO_MAP）。
// 这些文字会出现在对外可见的地方（比如 HTTP 接口返回的 msg、Hook 请求里的 err），要逐字保持一致。
var uvTexts = map[string]string{
	"E2BIG":           "argument list too long",
	"EACCES":          "permission denied",
	"EADDRINUSE":      "address already in use",
	"EADDRNOTAVAIL":   "address not available",
	"EAFNOSUPPORT":    "address family not supported",
	"EAGAIN":          "resource temporarily unavailable",
	"EAI_ADDRFAMILY":  "address family not supported",
	"EAI_AGAIN":       "temporary failure",
	"EAI_BADFLAGS":    "bad ai_flags value",
	"EAI_BADHINTS":    "invalid value for hints",
	"EAI_CANCELED":    "request canceled",
	"EAI_FAIL":        "permanent failure",
	"EAI_FAMILY":      "ai_family not supported",
	"EAI_MEMORY":      "out of memory",
	"EAI_NODATA":      "no address",
	"EAI_NONAME":      "unknown node or service",
	"EAI_OVERFLOW":    "argument buffer overflow",
	"EAI_PROTOCOL":    "resolved protocol is unknown",
	"EAI_SERVICE":     "service not available for socket type",
	"EAI_SOCKTYPE":    "socket type not supported",
	"EALREADY":        "connection already in progress",
	"EBADF":           "bad file descriptor",
	"EBUSY":           "resource busy or locked",
	"ECANCELED":       "operation canceled",
	"ECHARSET":        "invalid Unicode character",
	"ECONNABORTED":    "software caused connection abort",
	"ECONNREFUSED":    "connection refused",
	"ECONNRESET":      "connection reset by peer",
	"EDESTADDRREQ":    "destination address required",
	"EEXIST":          "file already exists",
	"EFAULT":          "bad address in system call argument",
	"EFBIG":           "file too large",
	"EHOSTUNREACH":    "host is unreachable",
	"EINTR":           "interrupted system call",
	"EINVAL":          "invalid argument",
	"EIO":             "i/o error",
	"EISCONN":         "socket is already connected",
	"EISDIR":          "illegal operation on a directory",
	"ELOOP":           "too many symbolic links encountered",
	"EMFILE":          "too many open files",
	"EMSGSIZE":        "message too long",
	"ENAMETOOLONG":    "name too long",
	"ENETDOWN":        "network is down",
	"ENETUNREACH":     "network is unreachable",
	"ENFILE":          "file table overflow",
	"ENOBUFS":         "no buffer space available",
	"ENODEV":          "no such device",
	"ENOENT":          "no such file or directory",
	"ENOMEM":          "not enough memory",
	"ENONET":          "machine is not on the network",
	"ENOPROTOOPT":     "protocol not available",
	"ENOSPC":          "no space left on device",
	"ENOSYS":          "function not implemented",
	"ENOTCONN":        "socket is not connected",
	"ENOTDIR":         "not a directory",
	"ENOTEMPTY":       "directory not empty",
	"ENOTSOCK":        "socket operation on non-socket",
	"ENOTSUP":         "operation not supported on socket",
	"EPERM":           "operation not permitted",
	"EPIPE":           "broken pipe",
	"EPROTO":          "protocol error",
	"EPROTONOSUPPORT": "protocol not supported",
	"EPROTOTYPE":      "protocol wrong type for socket",
	"ERANGE":          "result too large",
	"EROFS":           "read-only file system",
	"ESHUTDOWN":       "cannot send after transport endpoint shutdown",
	"ESPIPE":          "invalid seek",
	"ESRCH":           "no such process",
	"ETIMEDOUT":       "connection timed out",
	"ETXTBSY":         "text file is busy",
	"EXDEV":           "cross-device link not permitted",
	unknownName:       "unknown error",
	eofName:           "end of file",
	"ENXIO":           "no such device or address",
	"EMLINK":          "too many links",
	"EHOSTDOWN":       "host is down",
	"EREMOTEIO":       "remote I/O error",
}

// posixNames 是系统错误码到 libuv 错误名的对照（只列各平台 syscall 包里都有的错误码）。
// EWOULDBLOCK、EINPROGRESS、ENOBUFS 在官方版里统一当成 EAGAIN，见 normalizeAgain。
var posixNames = map[syscall.Errno]string{
	syscall.E2BIG:           "E2BIG",
	syscall.EACCES:          "EACCES",
	syscall.EADDRINUSE:      "EADDRINUSE",
	syscall.EADDRNOTAVAIL:   "EADDRNOTAVAIL",
	syscall.EAFNOSUPPORT:    "EAFNOSUPPORT",
	syscall.EAGAIN:          "EAGAIN",
	syscall.EALREADY:        "EALREADY",
	syscall.EBADF:           "EBADF",
	syscall.EBUSY:           "EBUSY",
	syscall.ECANCELED:       "ECANCELED",
	syscall.ECONNABORTED:    "ECONNABORTED",
	syscall.ECONNREFUSED:    "ECONNREFUSED",
	syscall.ECONNRESET:      "ECONNRESET",
	syscall.EDESTADDRREQ:    "EDESTADDRREQ",
	syscall.EEXIST:          "EEXIST",
	syscall.EFAULT:          "EFAULT",
	syscall.EFBIG:           "EFBIG",
	syscall.EHOSTUNREACH:    "EHOSTUNREACH",
	syscall.EINTR:           "EINTR",
	syscall.EINVAL:          "EINVAL",
	syscall.EIO:             "EIO",
	syscall.EISCONN:         "EISCONN",
	syscall.EISDIR:          "EISDIR",
	syscall.ELOOP:           "ELOOP",
	syscall.EMFILE:          "EMFILE",
	syscall.EMLINK:          "EMLINK",
	syscall.EMSGSIZE:        "EMSGSIZE",
	syscall.ENAMETOOLONG:    "ENAMETOOLONG",
	syscall.ENETDOWN:        "ENETDOWN",
	syscall.ENETUNREACH:     "ENETUNREACH",
	syscall.ENFILE:          "ENFILE",
	syscall.ENODEV:          "ENODEV",
	syscall.ENOENT:          "ENOENT",
	syscall.ENOMEM:          "ENOMEM",
	syscall.ENOPROTOOPT:     "ENOPROTOOPT",
	syscall.ENOSPC:          "ENOSPC",
	syscall.ENOSYS:          "ENOSYS",
	syscall.ENOTCONN:        "ENOTCONN",
	syscall.ENOTDIR:         "ENOTDIR",
	syscall.ENOTEMPTY:       "ENOTEMPTY",
	syscall.ENOTSOCK:        "ENOTSOCK",
	syscall.ENOTSUP:         "ENOTSUP",
	syscall.ENXIO:           "ENXIO",
	syscall.EPERM:           "EPERM",
	syscall.EPIPE:           "EPIPE",
	syscall.EPROTONOSUPPORT: "EPROTONOSUPPORT",
	syscall.EPROTOTYPE:      "EPROTOTYPE",
	syscall.ERANGE:          "ERANGE",
	syscall.EROFS:           "EROFS",
	syscall.ESPIPE:          "ESPIPE",
	syscall.ESRCH:           "ESRCH",
	syscall.ETIMEDOUT:       "ETIMEDOUT",
	syscall.EXDEV:           "EXDEV",
}

// ErrText 把 Go 的网络错误换成官方版的错误文字（libuv 的 uv_strerror 文字）。
// 规则和官方版 get_uv_errmsg 一致：先把系统错误码归到 libuv 错误名，再查文字表；
// 查不到的错误码输出 "Unknown system error <码>"，其中类 Unix 系统的码取负数，和 libuv 一致。
// io.EOF（对端正常关闭）是 "end of file"，截止时间到（读写超时）是 "connection timed out"。
// 没有系统错误码的 Go 错误，文字是 "unknown error"。
func ErrText(err error) string {
	if err == nil {
		return fmt.Sprintf("Unknown system error %d", 0)
	}
	if name, ok := uvName(err); ok {
		return uvTexts[name]
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Sprintf("Unknown system error %d", unknownCode(errno))
	}
	return uvTexts[unknownName]
}

// 官方版 SockException 的错误码（ZLToolKit Socket.h 的 ErrCode 枚举取值）。
// Hook 调用失败时，错误文字里的网络错误要写成「码(文字)」，所以要能从 Go 错误里分出码来。
const (
	SockEOF     = 1   // Err_eof：对端正常关闭
	SockTimeout = 2   // Err_timeout：超时
	SockRefused = 3   // Err_refused：连接被拒绝
	SockReset   = 4   // Err_reset：连接被重置
	SockDNS     = 5   // Err_dns：域名解析失败
	SockOther   = 255 // Err_other：其他错误
)

// SockErrCode 把 Go 的网络错误归到官方版 SockException 的错误码。
// 归类规则和官方版 toSockException 一致：被拒绝、超时、被重置各有自己的码，
// 对端关闭是 eof，域名解析失败是 dns，其余（含认不出的错误）都是 other。
func SockErrCode(err error) int {
	name, ok := uvName(err)
	switch {
	case !ok:
		return SockOther
	case name == eofName:
		return SockEOF
	case name == "ETIMEDOUT":
		return SockTimeout
	case name == "ECONNREFUSED":
		return SockRefused
	case name == "ECONNRESET":
		return SockReset
	case strings.HasPrefix(name, "EAI_"):
		return SockDNS
	}
	return SockOther
}

// uvName 把错误归类到 libuv 错误名；归不进去时返回 false。
func uvName(err error) (string, bool) {
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return eofName, true
	case errors.Is(err, os.ErrDeadlineExceeded):
		return "ETIMEDOUT", true
	case errors.Is(err, net.ErrClosed):
		return "EBADF", true
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return dnsName(dns), true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errnoName(errno)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "ETIMEDOUT", true
	}
	return "", false
}

// dnsName 把域名解析错误归到 libuv 的 EAI_* 名字。
func dnsName(e *net.DNSError) string {
	switch {
	case e.IsNotFound:
		return "EAI_NONAME"
	case e.IsTimeout, e.IsTemporary:
		return "EAI_AGAIN"
	}
	return "EAI_FAIL"
}

// errnoName 把系统错误码归到 libuv 错误名，平台差异（Windows 的 WSA 错误码）在 platformName 里处理。
func errnoName(e syscall.Errno) (string, bool) {
	if normalizeAgain(e) {
		return "EAGAIN", true
	}
	return platformName(e)
}
