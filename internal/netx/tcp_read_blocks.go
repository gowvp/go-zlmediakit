package netx

import (
	"net"
	"runtime"
)

// TCPReadBlocks 是有界用户态读缓冲缓存；不会阻塞读者等待其他会话归还。
// 并行读超过缓存时临时分配，归还溢出则丢弃。
type TCPReadBlocks struct {
	size int
	free chan []byte
}

// NewTCPReadBlocks 按当前Go worker数量限制空闲缓存，不随TCP会话数增长。
func NewTCPReadBlocks(size int) *TCPReadBlocks {
	return &TCPReadBlocks{size: size, free: make(chan []byte, max(4, 2*runtime.GOMAXPROCS(0)))}
}

// take 非阻塞取空闲读缓冲；并发超过上限时临时分配。
func (p *TCPReadBlocks) take() []byte {
	select {
	case b := <-p.free:
		return b
	default:
		return make([]byte, p.size)
	}
}

// Release 在最后一个同步消费者处理完后归还块；每个块仅归还原缓存一次。
func (p *TCPReadBlocks) Release(b []byte) {
	if cap(b) != p.size {
		return
	}
	select {
	case p.free <- b[:p.size]:
	default:
	}
}

// TCPBlockReader 读取裸TCP，沿用net.Conn的netpoll及截止时间。
// 只在fd可读时申请缓冲，成功后将所有权转移给调用方。
type TCPBlockReader interface {
	Read(*TCPReadBlocks) ([]byte, error)
}

// NewTCPBlockReader 对TLS、自定义net.Conn及不支持的平台返回nil。
func NewTCPBlockReader(c net.Conn) TCPBlockReader { return newTCPBlockReader(c) }
