//go:build !linux

package rtmp

import "net"

// setCork 在 macOS 和 Windows 上无需额外操作，官方在没有 MSG_MORE 的平台也只关闭 TCP_NODELAY。
func setCork(*net.TCPConn, bool) error { return nil }
