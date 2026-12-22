//go:build !linux

package rtspserver

import "net"

// applyMergeSocketFlags 在没有 MSG_MORE/TCP_CORK 的平台上只关掉 TCP_NODELAY，和官方版在这些平台上的行为一致。
// 设置失败只影响发送节奏，不影响正确性，所以忽略错误。
func applyMergeSocketFlags(c *net.TCPConn) {
	_ = c.SetNoDelay(false) // 尽力清理：失败只影响发送节奏
}
