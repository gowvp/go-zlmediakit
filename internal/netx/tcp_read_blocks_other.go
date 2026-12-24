//go:build !linux && !darwin

package netx

import "net"

// newTCPBlockReader 仅在支持的平台和裸TCP连接上启用共享读取，其他路径保持标准读取。
func newTCPBlockReader(net.Conn) TCPBlockReader { return nil }
