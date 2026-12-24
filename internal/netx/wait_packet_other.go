//go:build !linux && !darwin

package netx

import "net"

// WaitPacket 不支持窥探等待的平台直接保留原 ReadFrom 分配及收包方式。
func WaitPacket(net.PacketConn) error { return nil }
