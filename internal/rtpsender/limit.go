package rtpsender

// maxPendingFrames 允许编码和网络短暂错开，积压到八帧后等目标排空，避免占满分发环被踢掉。
const maxPendingFrames = 8

// WaitWritable 在接收下一包前检查本源的 TCP 发送队列。解除拥塞后重新检查，避免漏掉其他慢读目标。
func (c *MuxController) WaitWritable(cancel <-chan struct{}) bool {
	for {
		ready, stopped := c.pending()
		if ready == nil {
			return true
		}
		select {
		case <-ready:
		case <-stopped:
		case <-cancel:
			return false
		}
	}
}

// pending 只扫描本媒体源的外发列表。等待者共用一个信号，避免多个接收协程争抢同一次通知。
func (c *MuxController) pending() (<-chan struct{}, <-chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.sends {
		if e.limited && len(e.sub.C()) >= maxPendingFrames {
			if e.ready == nil {
				e.ready = make(chan struct{})
			}
			return e.ready, e.sender.stopCh
		}
	}
	return nil, nil
}

// resume 目标重新可写且队列已排空，通知全部等待者。本次信号不会被下次拥塞误用。
func (c *MuxController) resume(e *entry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e.ready != nil {
		close(e.ready)
		e.ready = nil
	}
}
