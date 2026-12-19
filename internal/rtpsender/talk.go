package rtpsender

// TalkTransport 是语音对讲复用的双向传输：写 RTP 与读对端 RTP 共用同一条连接。
type TalkTransport interface {
	// Send 发送一段已打好交织头的 RTP 数据（UDP 会忽略前 4 字节，TCP 忽略前 2 字节，由调用方 offset 决定）。
	Send(pkt []byte, tcp bool, offset int) error
	// UDP 为真表示底层是 UDP。
	UDP() bool
	// Acquire 在启动时登记引用，目标下线后不再接纳新发送者。
	Acquire() bool
	// Release 在停止时归还一份引用，让最后一路外发负责释放已下线的目标。
	Release()
	// LocalPort 是收流连接当前绑定的端口。
	LocalPort() uint16
}
