//go:build !linux && !darwin

package netx

import "net"

func newTCPBlockReader(net.Conn) TCPBlockReader { return nil }
