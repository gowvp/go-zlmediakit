//go:build linux && (386 || amd64 || arm)

package netx

// soReusePort 是 SO_REUSEPORT 的套接字选项号。标准库 syscall 在 linux/386、linux/amd64、linux/arm 上
// 没有导出这个常量，只能自己写：这三个架构用的是内核头文件 asm-generic/socket.h 里的值 15，
// golang.org/x/sys/unix 在这三个架构上的取值也是 0xf。
const soReusePort = 0xf
